package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
	"aegisvision/backend/internal/platform/logger"
)

const agentRouteTTL = 30 * time.Second

// RouteRegistry records which ingest instance holds each online Agent's stream.
type RouteRegistry interface {
	SetAgentRoute(ctx context.Context, nodeID, ingestInstanceID string, ttl time.Duration) error
}

// GatewayDeps holds explicit dependencies for the AgentGateway gRPC server.
type GatewayDeps struct {
	InstanceID string
	AgentToken string
	Repo       Repository
	Redis      RouteRegistry
	Processor  *Processor
	Logger     *slog.Logger
}

// Gateway implements agentv1.AgentGatewayServer and routes scheduler commands to connected Agents.
type Gateway struct {
	agentv1.UnimplementedAgentGatewayServer

	instanceID string
	agentToken string
	repo       Repository
	redis      RouteRegistry
	processor  *Processor
	log        *slog.Logger

	mu      sync.RWMutex
	streams map[string]chan *agentv1.PlatformDownstream
}

// NewGateway creates an AgentGateway gRPC server instance.
func NewGateway(deps GatewayDeps) *Gateway {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &Gateway{
		instanceID: deps.InstanceID,
		agentToken: deps.AgentToken,
		repo:       deps.Repo,
		redis:      deps.Redis,
		processor:  deps.Processor,
		log:        deps.Logger,
		streams:    make(map[string]chan *agentv1.PlatformDownstream),
	}
}

func (g *Gateway) authenticateMetadata(ctx context.Context) (string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if g.agentToken != "" {
		vals := md.Get("x-agent-token")
		if len(vals) == 0 || vals[0] != g.agentToken {
			return "", status.Error(codes.Unauthenticated, "invalid x-agent-token")
		}
	}
	nodeID := ""
	if vals := md.Get("x-node-id"); len(vals) > 0 {
		nodeID = vals[0]
	}
	return nodeID, nil
}

// ControlStream handles bidirectional Agent registration, heartbeats, command ACKs, and downstream commands.
func (g *Gateway) ControlStream(stream grpc.BidiStreamingServer[agentv1.AgentUpstream, agentv1.PlatformDownstream]) error {
	ctx := stream.Context()
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(logger.MetadataTraceID); len(vals) > 0 {
			ctx = logger.WithTraceID(ctx, vals[0])
		}
	}
	ctx, _ = logger.EnsureTraceID(ctx)
	nodeID, err := g.authenticateMetadata(ctx)
	if err != nil {
		return err
	}

	sendCh := make(chan *agentv1.PlatformDownstream, 64)
	registeredNode := ""
	registerStream := func(id string) {
		if id == "" || id == registeredNode {
			return
		}
		g.mu.Lock()
		if registeredNode != "" {
			delete(g.streams, registeredNode)
		}
		g.streams[id] = sendCh
		registeredNode = id
		g.mu.Unlock()
	}
	if nodeID != "" {
		registerStream(nodeID)
	}
	defer func() {
		if registeredNode != "" {
			g.mu.Lock()
			if cur, ok := g.streams[registeredNode]; ok && cur == sendCh {
				delete(g.streams, registeredNode)
			}
			g.mu.Unlock()
		}
	}()

	writeCtx, cancelWrite := context.WithCancel(ctx)
	defer cancelWrite()

	writeErrCh := make(chan error, 1)
	go func() {
		for {
			select {
			case <-writeCtx.Done():
				writeErrCh <- nil
				return
			case msg := <-sendCh:
				if sendErr := stream.Send(msg); sendErr != nil {
					writeErrCh <- sendErr
					return
				}
			}
		}
	}()

	for {
		up, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			cancelWrite()
			<-writeErrCh
			return nil
		}
		if recvErr != nil {
			cancelWrite()
			<-writeErrCh
			return recvErr
		}

		switch p := up.GetPayload().(type) {
		case *agentv1.AgentUpstream_Register:
			reg := p.Register
			registerStream(reg.GetNodeId())
			if g.repo != nil {
				hw := reg.GetHardware()
				metaMap := map[string]any{"agent_version": reg.GetAgentVersion()}
				if rv := reg.GetRuntimeVersion(); rv != "" {
					metaMap["runtime_version"] = rv
				}
				metaBytes, _ := json.Marshal(metaMap)
				if err := g.repo.UpsertAgentNode(ctx, NodeRegistration{
					NodeID:            reg.GetNodeId(),
					Hostname:          reg.GetHostname(),
					IPAddr:            reg.GetIpAddr(),
					Arch:              hw.GetArch(),
					Accelerator:       hw.GetAccelerator(),
					GPUModel:          hw.GetGpuModel(),
					CUDAVersion:       hw.GetCudaVersion(),
					RuntimeAPIVersion: hw.GetRuntimeApiVersion(),
					RuntimeStatus:     reg.GetRuntimeStatus(),
					VRAMTotalMB:       int(hw.GetVramTotalMb()),
					VRAMFreeMB:        int(hw.GetVramFreeMb()),
					MaxVideoStreams:   int(hw.GetMaxVideoStreams()),
					Meta:              metaBytes,
				}); err != nil {
					g.log.Warn("upsert agent node failed", "node_id", reg.GetNodeId(), "err", err)
				}
				loadedIDs := make([]string, 0, len(reg.GetLoadedOperators()))
				for _, op := range reg.GetLoadedOperators() {
					loadedIDs = append(loadedIDs, op.GetOperatorVersionId())
					_ = g.repo.UpdateNodeOperatorState(ctx, reg.GetNodeId(), op.GetOperatorVersionId(), op.GetState(), int(op.GetRefCount()), int(op.GetActualVramMb()), op.GetErrorMessage())
				}
				if reg.GetRuntimeStatus() == "ready" {
					if rec, ok := g.repo.(interface {
						ReconcileNodeOperators(ctx context.Context, nodeID string, loadedVersionIDs []string) error
					}); ok {
						_ = rec.ReconcileNodeOperators(ctx, reg.GetNodeId(), loadedIDs)
					}
				}
			}
			if g.redis != nil && reg.GetNodeId() != "" {
				if err := g.redis.SetAgentRoute(ctx, reg.GetNodeId(), g.instanceID, agentRouteTTL); err != nil {
					g.log.Warn("set agent route failed", "node_id", reg.GetNodeId(), "err", err)
				}
			}

		case *agentv1.AgentUpstream_Heartbeat:
			hb := p.Heartbeat
			registerStream(hb.GetNodeId())
			if g.redis != nil && hb.GetNodeId() != "" {
				_ = g.redis.SetAgentRoute(ctx, hb.GetNodeId(), g.instanceID, agentRouteTTL)
			}
			if g.repo != nil {
				var metaBytes []byte
				vramTotal, vramFree := 0, 0
				if hm := hb.GetHostMetrics(); hm != nil {
					vramTotal = int(hm.GetVramTotalMb())
					vramFree = int(hm.GetVramFreeMb())
					metaBytes, _ = json.Marshal(map[string]any{
						"cpu_percent":        hm.GetCpuPercent(),
						"memory_percent":     hm.GetMemoryPercent(),
						"gpu_percent":        hm.GetGpuPercent(),
						"gpu_memory_percent": hm.GetGpuMemoryPercent(),
						"has_gpu":            hm.GetHasGpu(),
						"gpu_temp_c":         hm.GetGpuTempC(),
					})
				} else {
					metaBytes = []byte(`{}`)
				}
				_ = g.repo.UpdateAgentHeartbeat(ctx, NodeHeartbeatUpdate{
					NodeID:         hb.GetNodeId(),
					RunningStreams: len(hb.GetRunningPipelines()),
					VRAMTotalMB:    vramTotal,
					VRAMFreeMB:     vramFree,
					RuntimeStatus:  hb.GetRuntimeStatus(),
					Meta:           metaBytes,
				})
				loadedIDs := make([]string, 0, len(hb.GetLoadedOperators()))
				for _, op := range hb.GetLoadedOperators() {
					loadedIDs = append(loadedIDs, op.GetOperatorVersionId())
					_ = g.repo.UpdateNodeOperatorState(ctx, hb.GetNodeId(), op.GetOperatorVersionId(), op.GetState(), int(op.GetRefCount()), int(op.GetActualVramMb()), op.GetErrorMessage())
				}
				if hb.GetRuntimeStatus() == "ready" {
					if rec, ok := g.repo.(interface {
						ReconcileNodeOperators(ctx context.Context, nodeID string, loadedVersionIDs []string) error
					}); ok {
						_ = rec.ReconcileNodeOperators(ctx, hb.GetNodeId(), loadedIDs)
					}
				}
				for _, pipe := range hb.GetRunningPipelines() {
					_ = g.repo.UpdateTaskState(ctx, pipe.GetTaskId(), pipe.GetActualState(), pipe.GetErrorMessage())
				}
			}

		case *agentv1.AgentUpstream_CommandAck:
			ack := p.CommandAck
			if g.repo == nil {
				continue
			}
			switch ack.GetKind() {
			case "deploy_operator":
				st := "loaded"
				if !ack.GetAccepted() {
					st = "failed"
				}
				_ = g.repo.UpdateNodeOperatorState(ctx, registeredNode, ack.GetTargetId(), st, 0, int(ack.GetActualVramMb()), ack.GetErrorMessage())
			case "unload_operator":
				if ack.GetAccepted() {
					_ = g.repo.UpdateNodeOperatorState(ctx, registeredNode, ack.GetTargetId(), "unloaded", 0, 0, "")
				} else {
					_ = g.repo.UpdateNodeOperatorState(ctx, registeredNode, ack.GetTargetId(), "loaded", 1, 0, ack.GetErrorMessage())
				}
			case "upsert_pipeline":
				st := "running"
				if !ack.GetAccepted() {
					st = "failed"
				}
				_ = g.repo.UpdateTaskState(ctx, ack.GetTargetId(), st, ack.GetErrorMessage())
			case "remove_pipeline":
				if ack.GetAccepted() {
					_ = g.repo.UpdateTaskState(ctx, ack.GetTargetId(), "stopped", "")
				}
			case "upgrade_node":
				if ackStore, ok := g.redis.(interface {
					SetJSON(ctx context.Context, key string, val any, ttl time.Duration) error
				}); ok && ack.GetCommandId() != "" {
					_ = ackStore.SetJSON(ctx, "aegis:node_upgrade:ack:"+ack.GetCommandId(), map[string]any{
						"node_id":       registeredNode,
						"accepted":      ack.GetAccepted(),
						"error_message": ack.GetErrorMessage(),
						"updated_at":    time.Now().UTC().Format(time.RFC3339),
					}, 30*time.Minute)
				}
			}
		}
	}
}

// StreamLiveFrames ingests high-frequency transient detection frames.
func (g *Gateway) StreamLiveFrames(stream grpc.ClientStreamingServer[agentv1.LiveFrameBatch, agentv1.StreamAck]) error {
	ctx := stream.Context()
	if _, err := g.authenticateMetadata(ctx); err != nil {
		return err
	}

	var count int64
	for {
		batch, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&agentv1.StreamAck{ReceivedFrames: count})
		}
		if err != nil {
			return err
		}
		for _, frame := range batch.GetFrames() {
			count++
			if g.processor != nil {
				if procErr := g.processor.ProcessLiveFrame(ctx, frame); procErr != nil {
					g.log.Warn("process live frame error", "task_id", frame.GetTaskId(), "err", procErr)
				}
			}
		}
	}
}

// ReportBufferedEvents ingests offline-cached abnormal events with event_id idempotency.
func (g *Gateway) ReportBufferedEvents(stream grpc.BidiStreamingServer[agentv1.BufferedEvent, agentv1.EventAck]) error {
	ctx := stream.Context()
	if _, err := g.authenticateMetadata(ctx); err != nil {
		return err
	}

	for {
		evt, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		ack := &agentv1.EventAck{
			EventId:  evt.GetEventId(),
			Accepted: true,
		}
		if g.processor != nil {
			if procErr := g.processor.ProcessBufferedEvent(ctx, evt); procErr != nil {
				ack.Accepted = false
				ack.ErrorMessage = procErr.Error()
			}
		}
		if sendErr := stream.Send(ack); sendErr != nil {
			return sendErr
		}
	}
}

// routedCommandEnvelope mirrors the RabbitMQ aegis.control JSON contract without importing internal/scheduler.
type routedCommandEnvelope struct {
	CommandID      string `json:"command_id"`
	NodeID         string `json:"node_id"`
	CommandType    string `json:"command_type"`
	DeployOperator *struct {
		OperatorVersionID string `json:"operator_version_id"`
		OperatorKey       string `json:"operator_key"`
		Version           string `json:"version"`
		DownloadURL       string `json:"download_url"`
		SHA256            string `json:"sha256"`
		EstimatedVRAMMB   int32  `json:"estimated_vram_mb"`
	} `json:"deploy_operator"`
	UnloadOperator *struct {
		OperatorVersionID string `json:"operator_version_id"`
	} `json:"unload_operator"`
	UpsertPipeline *struct {
		TaskID         string `json:"task_id"`
		CameraID       string `json:"camera_id"`
		StreamURL      string `json:"stream_url"`
		StreamProtocol string `json:"stream_protocol"`
		ROIs           []struct {
			ROIID   string          `json:"roi_id"`
			Name    string          `json:"name"`
			ROIType string          `json:"roi_type"`
			Points  json.RawMessage `json:"points"`
		} `json:"rois"`
		DAGSpec         json.RawMessage `json:"dag_spec"`
		LeaseID         string          `json:"lease_id"`
		LeaseTTLSeconds int32           `json:"lease_ttl_seconds"`
		ConfigVersion   int64           `json:"config_version"`
	} `json:"upsert_pipeline"`
	RemovePipeline *struct {
		TaskID   string `json:"task_id"`
		CameraID string `json:"camera_id"`
		Reason   string `json:"reason"`
	} `json:"remove_pipeline"`
	RenewLease *struct {
		TaskID             string `json:"task_id"`
		CameraID           string `json:"camera_id"`
		LeaseID            string `json:"lease_id"`
		LeaseTTLSeconds    int32  `json:"lease_ttl_seconds"`
		RefreshedStreamURL string `json:"refreshed_stream_url"`
	} `json:"renew_lease"`
	UpgradeNode *struct {
		JobID         string `json:"job_id"`
		TargetVersion string `json:"target_version"`
		Profile       string `json:"profile"`
		DownloadURL   string `json:"download_url"`
		SHA256        string `json:"sha256"`
	} `json:"upgrade_node"`
}

// HandleRoutedCommand translates a RabbitMQ aegis.control message into PlatformDownstream protobuf.
func (g *Gateway) HandleRoutedCommand(_ context.Context, raw []byte) error {
	var env routedCommandEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("unmarshal routed command: %w", err)
	}

	var down *agentv1.PlatformDownstream
	switch env.CommandType {
	case "deploy_operator":
		if env.DeployOperator == nil {
			return nil
		}
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_DeployOperator{
				DeployOperator: &agentv1.DeployOperatorCommand{
					CommandId:         env.CommandID,
					OperatorVersionId: env.DeployOperator.OperatorVersionID,
					OperatorKey:       env.DeployOperator.OperatorKey,
					Version:           env.DeployOperator.Version,
					DownloadUrl:       env.DeployOperator.DownloadURL,
					Sha256:            env.DeployOperator.SHA256,
					EstimatedVramMb:   env.DeployOperator.EstimatedVRAMMB,
				},
			},
		}
	case "unload_operator":
		if env.UnloadOperator == nil {
			return nil
		}
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_UnloadOperator{
				UnloadOperator: &agentv1.UnloadOperatorCommand{
					CommandId:         env.CommandID,
					OperatorVersionId: env.UnloadOperator.OperatorVersionID,
				},
			},
		}
	case "upsert_pipeline":
		if env.UpsertPipeline == nil {
			return nil
		}
		pbROIs := make([]*agentv1.ROI, 0, len(env.UpsertPipeline.ROIs))
		for _, r := range env.UpsertPipeline.ROIs {
			pbROIs = append(pbROIs, toProtoROI(r.ROIID, r.Name, r.ROIType, r.Points))
		}
		pbDAG := toProtoPipelineDAG(env.UpsertPipeline.DAGSpec, pbROIs)
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_UpsertPipeline{
				UpsertPipeline: &agentv1.UpsertPipelineCommand{
					CommandId:       env.CommandID,
					TaskId:          env.UpsertPipeline.TaskID,
					CameraId:        env.UpsertPipeline.CameraID,
					StreamUrl:       env.UpsertPipeline.StreamURL,
					StreamProtocol:  env.UpsertPipeline.StreamProtocol,
					Dag:             pbDAG,
					LeaseId:         env.UpsertPipeline.LeaseID,
					LeaseTtlSeconds: env.UpsertPipeline.LeaseTTLSeconds,
					ConfigVersion:   env.UpsertPipeline.ConfigVersion,
				},
			},
		}
	case "remove_pipeline":
		if env.RemovePipeline == nil {
			return nil
		}
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_RemovePipeline{
				RemovePipeline: &agentv1.RemovePipelineCommand{
					CommandId: env.CommandID,
					TaskId:    env.RemovePipeline.TaskID,
					CameraId:  env.RemovePipeline.CameraID,
					Reason:    env.RemovePipeline.Reason,
				},
			},
		}
	case "renew_lease":
		if env.RenewLease == nil {
			return nil
		}
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_RenewLease{
				RenewLease: &agentv1.RenewLeaseCommand{
					TaskId:             env.RenewLease.TaskID,
					CameraId:           env.RenewLease.CameraID,
					LeaseId:            env.RenewLease.LeaseID,
					LeaseTtlSeconds:    env.RenewLease.LeaseTTLSeconds,
					RefreshedStreamUrl: env.RenewLease.RefreshedStreamURL,
				},
			},
		}
	case "upgrade_node":
		if env.UpgradeNode == nil {
			return nil
		}
		down = &agentv1.PlatformDownstream{
			Payload: &agentv1.PlatformDownstream_UpgradeNode{
				UpgradeNode: &agentv1.UpgradeNodeCommand{
					CommandId:     env.CommandID,
					JobId:         env.UpgradeNode.JobID,
					TargetVersion: env.UpgradeNode.TargetVersion,
					Profile:       env.UpgradeNode.Profile,
					DownloadUrl:   env.UpgradeNode.DownloadURL,
					Sha256:        env.UpgradeNode.SHA256,
				},
			},
		}
	default:
		return nil
	}

	g.mu.RLock()
	ch, online := g.streams[env.NodeID]
	g.mu.RUnlock()
	if !online {
		g.log.Warn("target agent node not connected to this ingest instance", "node_id", env.NodeID, "command_type", env.CommandType)
		return nil
	}

	select {
	case ch <- down:
		return nil
	default:
		return fmt.Errorf("agent %q downstream command buffer full", env.NodeID)
	}
}

func toProtoROI(id, name, roiType string, rawPoints json.RawMessage) *agentv1.ROI {
	var pts []struct {
		X float32 `json:"x"`
		Y float32 `json:"y"`
	}
	_ = json.Unmarshal(rawPoints, &pts)
	pbPts := make([]*agentv1.Point, 0, len(pts))
	for _, pt := range pts {
		pbPts = append(pbPts, &agentv1.Point{X: pt.X, Y: pt.Y})
	}
	return &agentv1.ROI{
		RoiId:   id,
		Name:    name,
		RoiType: roiType,
		Points:  pbPts,
	}
}

func toProtoPipelineDAG(raw json.RawMessage, rois []*agentv1.ROI) *agentv1.PipelineDAGSpec {
	var parsed struct {
		TargetFPS int32 `json:"target_fps"`
		Nodes     []struct {
			NodeID            string         `json:"node_id"`
			OperatorVersionID string         `json:"operator_version_id"`
			Params            map[string]any `json:"params"`
			ROIIDs            []string       `json:"roi_ids"`
			MinConfidence     float32        `json:"min_confidence"`
			MaxFPS            int32          `json:"max_fps"`
			EmitOutput        bool           `json:"emit_output"`
		} `json:"nodes"`
		Edges []struct {
			FromNodeID   string   `json:"from_node_id"`
			FromPort     string   `json:"from_port"`
			ToNodeID     string   `json:"to_node_id"`
			ToPort       string   `json:"to_port"`
			FilterLabels []string `json:"filter_labels"`
		} `json:"edges"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if parsed.TargetFPS <= 0 {
		parsed.TargetFPS = 5
	}
	pbNodes := make([]*agentv1.DAGNodeSpec, 0, len(parsed.Nodes))
	for _, n := range parsed.Nodes {
		paramsBytes, _ := json.Marshal(n.Params)
		if len(paramsBytes) == 0 || string(paramsBytes) == "null" {
			paramsBytes = []byte(`{}`)
		}
		pbNodes = append(pbNodes, &agentv1.DAGNodeSpec{
			NodeId:            n.NodeID,
			OperatorVersionId: n.OperatorVersionID,
			ParamsJson:        string(paramsBytes),
			RoiIds:            n.ROIIDs,
			MinConfidence:     n.MinConfidence,
			MaxFps:            n.MaxFPS,
			EmitOutput:        n.EmitOutput,
		})
	}
	pbEdges := make([]*agentv1.DAGEdgeSpec, 0, len(parsed.Edges))
	for _, e := range parsed.Edges {
		pbEdges = append(pbEdges, &agentv1.DAGEdgeSpec{
			FromNodeId:   e.FromNodeID,
			FromPort:     e.FromPort,
			ToNodeId:     e.ToNodeID,
			ToPort:       e.ToPort,
			FilterLabels: e.FilterLabels,
		})
	}
	return &agentv1.PipelineDAGSpec{
		TargetFps: parsed.TargetFPS,
		Rois:      rois,
		Nodes:     pbNodes,
		Edges:     pbEdges,
	}
}
