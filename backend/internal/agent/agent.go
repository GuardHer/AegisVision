package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
	runtimev1 "aegisvision/backend/gen/go/runtime/v1"
	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/version"
)

// NodeAgentDeps configures a compute-host NodeAgent talking to 1 local UnifiedOperatorRuntime.
type NodeAgentDeps struct {
	NodeID            string
	Hostname          string
	IPAddr            string
	IngestAddr        string
	AgentToken        string
	AgentVersion      string
	MaxStreams        int
	HeartbeatInterval time.Duration
	RuntimeClient     *UnifiedRuntimeClient
	Buffer            *LocalBuffer
	NodeUpdaterURL    string
	NodeUpdaterToken  string
	NodeUpgradeDir    string
	Logger            *slog.Logger
}

// NodeAgent maintains outbound gRPC connectivity to aegis-ingest, delegates operator and pipeline
// commands to the local UnifiedOperatorRuntime, and enforces split forwarding (in-memory live frames
// vs SQLite-WAL buffered abnormal events).
type NodeAgent struct {
	nodeID            string
	hostname          string
	ipAddr            string
	ingestAddr        string
	agentToken        string
	agentVersion      string
	maxStreams        int
	heartbeatInterval time.Duration
	runtimeClient     *UnifiedRuntimeClient
	buffer            *LocalBuffer
	nodeUpdaterURL    string
	nodeUpdaterToken  string
	nodeUpgradeDir    string
	log               *slog.Logger

	online         atomic.Bool
	liveCh         chan *agentv1.DetectionFrame
	runtimeReadyCh chan struct{}

	cmdMu sync.Mutex
}

// NewNodeAgent constructs a NodeAgent.
func NewNodeAgent(deps NodeAgentDeps) *NodeAgent {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.MaxStreams <= 0 {
		deps.MaxStreams = 16
	}
	if deps.HeartbeatInterval <= 0 {
		deps.HeartbeatInterval = 5 * time.Second
	}
	if deps.AgentVersion == "" {
		deps.AgentVersion = version.Current("aegis-agent").Version
	}
	na := &NodeAgent{
		nodeID:            deps.NodeID,
		hostname:          deps.Hostname,
		ipAddr:            deps.IPAddr,
		ingestAddr:        deps.IngestAddr,
		agentToken:        deps.AgentToken,
		agentVersion:      deps.AgentVersion,
		maxStreams:        deps.MaxStreams,
		heartbeatInterval: deps.HeartbeatInterval,
		runtimeClient:     deps.RuntimeClient,
		buffer:            deps.Buffer,
		nodeUpdaterURL:    deps.NodeUpdaterURL,
		nodeUpdaterToken:  deps.NodeUpdaterToken,
		nodeUpgradeDir:    deps.NodeUpgradeDir,
		log:               deps.Logger,
		liveCh:            make(chan *agentv1.DetectionFrame, 64),
		runtimeReadyCh:    make(chan struct{}, 1),
	}
	if na.runtimeClient != nil {
		na.runtimeClient.SetResultHandler(na.HandleRuntimeResult)
		na.runtimeClient.SetOnReadyHandler(na.notifyRuntimeReady)
	}
	return na
}

func (a *NodeAgent) notifyRuntimeReady() {
	select {
	case a.runtimeReadyCh <- struct{}{}:
	default:
	}
}

// HandleRuntimeResult applies strict split-forwarding:
// - Normal/heartbeat frames: in-memory drop-oldest live channel ONLY (never written to disk).
// - Abnormal/snapshot frames: sent live when connected; persisted to SQLite/WAL when offline.
func (a *NodeAgent) HandleRuntimeResult(ctx context.Context, res *runtimev1.PipelineFrameResult) {
	if res == nil {
		return
	}
	frame := runtimeResultToAgentFrame(res)
	abnormal := isAbnormalFrame(frame)

	if !a.online.Load() {
		if abnormal && a.buffer != nil {
			evt := &agentv1.BufferedEvent{
				EventId:    uuid.Must(uuid.NewV7()).String(),
				Frame:      frame,
				CachedAtMs: time.Now().UTC().UnixMilli(),
			}
			if err := a.buffer.Enqueue(ctx, evt); err != nil {
				a.log.Error("enqueue offline abnormal event failed", "err", err)
			}
		}
		return
	}

	select {
	case a.liveCh <- frame:
	default:
		if abnormal && a.buffer != nil {
			_ = a.buffer.Enqueue(ctx, &agentv1.BufferedEvent{
				EventId:    uuid.Must(uuid.NewV7()).String(),
				Frame:      frame,
				CachedAtMs: time.Now().UTC().UnixMilli(),
			})
			return
		}
		select {
		case <-a.liveCh:
		default:
		}
		select {
		case a.liveCh <- frame:
		default:
		}
	}
}

// ExecuteCommand dispatches a single downstream platform command to the local UnifiedOperatorRuntime.
func (a *NodeAgent) ExecuteCommand(ctx context.Context, msg *agentv1.PlatformDownstream) *agentv1.CommandAck {
	a.cmdMu.Lock()
	defer a.cmdMu.Unlock()

	if upg := msg.GetUpgradeNode(); upg != nil {
		err := a.handleUpgradeNode(ctx, upg)
		return &agentv1.CommandAck{
			CommandId:    upg.GetCommandId(),
			TargetId:     upg.GetJobId(),
			Kind:         "upgrade_node",
			Accepted:     err == nil,
			ErrorMessage: errString(err),
		}
	}

	if a.runtimeClient == nil {
		return &agentv1.CommandAck{Accepted: false, ErrorMessage: "unified runtime client not configured"}
	}

	switch p := msg.GetPayload().(type) {
	case *agentv1.PlatformDownstream_DeployOperator:
		cmd := p.DeployOperator
		vramMB, err := a.runtimeClient.DeployOperator(ctx, cmd)
		return &agentv1.CommandAck{
			CommandId:    cmd.GetCommandId(),
			TargetId:     cmd.GetOperatorVersionId(),
			Kind:         "deploy_operator",
			Accepted:     err == nil,
			ErrorMessage: errString(err),
			ActualVramMb: vramMB,
		}
	case *agentv1.PlatformDownstream_UnloadOperator:
		cmd := p.UnloadOperator
		err := a.runtimeClient.UnloadOperator(ctx, cmd)
		return &agentv1.CommandAck{
			CommandId:    cmd.GetCommandId(),
			TargetId:     cmd.GetOperatorVersionId(),
			Kind:         "unload_operator",
			Accepted:     err == nil,
			ErrorMessage: errString(err),
		}
	case *agentv1.PlatformDownstream_UpsertPipeline:
		cmd := p.UpsertPipeline
		err := a.runtimeClient.UpsertPipeline(ctx, cmd)
		return &agentv1.CommandAck{
			CommandId:    cmd.GetCommandId(),
			TargetId:     cmd.GetTaskId(),
			Kind:         "upsert_pipeline",
			Accepted:     err == nil,
			ErrorMessage: errString(err),
		}
	case *agentv1.PlatformDownstream_RemovePipeline:
		cmd := p.RemovePipeline
		err := a.runtimeClient.RemovePipeline(ctx, cmd)
		return &agentv1.CommandAck{
			CommandId:    cmd.GetCommandId(),
			TargetId:     cmd.GetTaskId(),
			Kind:         "remove_pipeline",
			Accepted:     err == nil,
			ErrorMessage: errString(err),
		}
	case *agentv1.PlatformDownstream_RenewLease:
		cmd := p.RenewLease
		if err := a.runtimeClient.RenewLease(ctx, cmd); err != nil {
			a.log.Warn("renew lease failed", "camera_id", cmd.GetCameraId(), "err", err)
		}
		return nil
	default:
		return nil
	}
}

// FlushBufferedEvents replays all offline-buffered abnormal events over ReportBufferedEvents.
func (a *NodeAgent) FlushBufferedEvents(ctx context.Context, client agentv1.AgentGatewayClient) error {
	if a.buffer == nil {
		return nil
	}
	outCtx := a.outgoingContext(ctx)
	for {
		batch, err := a.buffer.PeekBatch(ctx, 50)
		if err != nil {
			return fmt.Errorf("peek buffered events: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		stream, err := client.ReportBufferedEvents(outCtx)
		if err != nil {
			return fmt.Errorf("open ReportBufferedEvents stream: %w", err)
		}
		for _, evt := range batch {
			if err := stream.Send(evt); err != nil {
				_ = stream.CloseSend()
				return fmt.Errorf("send buffered event %s: %w", evt.GetEventId(), err)
			}
			ack, err := stream.Recv()
			if err != nil {
				_ = stream.CloseSend()
				return fmt.Errorf("recv event ack %s: %w", evt.GetEventId(), err)
			}
			if ack.GetAccepted() {
				if delErr := a.buffer.Delete(ctx, ack.GetEventId()); delErr != nil {
					a.log.Warn("delete acked buffered event failed", "event_id", ack.GetEventId(), "err", delErr)
				}
			}
		}
		_ = stream.CloseSend()
	}
}

// Run starts local runtime result pumping and maintains outbound gRPC connectivity to aegis-ingest.
func (a *NodeAgent) Run(ctx context.Context) error {
	if a.runtimeClient != nil {
		a.runtimeClient.StartResultStream(ctx)
	}
	backoffDelay := time.Second
	for {
		err := a.runSession(ctx)
		wasOnline := a.online.Swap(false)
		if wasOnline {
			backoffDelay = time.Second
		}
		if ctx.Err() != nil {
			return nil
		}
		a.log.Warn("agent session disconnected; reconnecting", "backoff", backoffDelay, "err", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoffDelay):
		}
		if backoffDelay < 10*time.Second {
			backoffDelay *= 2
		}
	}
}

func (a *NodeAgent) buildHardwareAndOperators(ctx context.Context) (*agentv1.NodeHardwareProfile, []*agentv1.LoadedOperatorStatus, string, string) {
	hw := &agentv1.NodeHardwareProfile{
		Arch:              runtime.GOARCH,
		Accelerator:       "cpu",
		RuntimeApiVersion: "1.0",
		MaxVideoStreams:   int32(a.maxStreams), // #nosec G115 -- stream cap
	}
	runtimeStatus := "offline"
	runtimeVersion := ""
	var loaded []*agentv1.LoadedOperatorStatus

	if a.runtimeClient != nil {
		pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if h, err := a.runtimeClient.Health(pCtx); err == nil && h != nil {
			if h.GetReady() {
				runtimeStatus = "ready"
			}
			runtimeVersion = h.GetRuntimeVersion()
			if rhw := h.GetHardware(); rhw != nil {
				if rhw.GetArch() != "" {
					hw.Arch = rhw.GetArch()
				}
				if rhw.GetAccelerator() != "" {
					hw.Accelerator = rhw.GetAccelerator()
				}
				hw.GpuModel = rhw.GetGpuModel()
				hw.CudaVersion = rhw.GetCudaVersion()
				if rhw.GetRuntimeApiVersion() != "" {
					hw.RuntimeApiVersion = rhw.GetRuntimeApiVersion()
				}
				hw.VramTotalMb = rhw.GetVramTotalMb()
				hw.VramFreeMb = rhw.GetVramFreeMb()
				if rhw.GetMaxVideoStreams() > 0 {
					hw.MaxVideoStreams = rhw.GetMaxVideoStreams()
				}
			}
		}
		if ops, err := a.runtimeClient.ListLoadedOperators(pCtx); err == nil {
			loaded = ops
		}
		cancel()
	}
	return hw, loaded, runtimeStatus, runtimeVersion
}

func (a *NodeAgent) runSession(ctx context.Context) error {
	conn, err := grpc.NewClient(
		a.ingestAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  500 * time.Millisecond,
				Multiplier: 1.5,
				Jitter:     0.2,
				MaxDelay:   5 * time.Second,
			},
			MinConnectTimeout: 3 * time.Second,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                15 * time.Second,
			Timeout:             5 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return fmt.Errorf("dial ingest %q: %w", a.ingestAddr, err)
	}
	defer func() { _ = conn.Close() }()

	client := agentv1.NewAgentGatewayClient(conn)
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	outCtx := a.outgoingContext(sessionCtx)
	ctrl, err := client.ControlStream(outCtx)
	if err != nil {
		return fmt.Errorf("open ControlStream: %w", err)
	}

	var sendMu sync.Mutex
	sendUpstream := func(msg *agentv1.AgentUpstream) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return ctrl.Send(msg)
	}

	sendRegister := func() (string, error) {
		hw, loadedOps, rtStatus, rtVersion := a.buildHardwareAndOperators(sessionCtx)
		if err := sendUpstream(&agentv1.AgentUpstream{
			Payload: &agentv1.AgentUpstream_Register{
				Register: &agentv1.RegisterRequest{
					NodeId:          a.nodeID,
					Hostname:        a.hostname,
					IpAddr:          a.ipAddr,
					AgentVersion:    a.agentVersion,
					Hardware:        hw,
					LoadedOperators: loadedOps,
					RuntimeStatus:   rtStatus,
					RuntimeVersion:  rtVersion,
				},
			},
		}); err != nil {
			return rtStatus, err
		}
		return rtStatus, nil
	}

	rtStatus, err := sendRegister()
	if err != nil {
		return fmt.Errorf("send RegisterRequest: %w", err)
	}

	a.online.Store(true)
	a.log.Info("connected to aegis-ingest", "node_id", a.nodeID, "ingest_addr", a.ingestAddr, "runtime_status", rtStatus)

	go func() {
		if flushErr := a.FlushBufferedEvents(sessionCtx, client); flushErr != nil && sessionCtx.Err() == nil {
			a.log.Warn("flush buffered events on reconnect failed", "err", flushErr)
		}
	}()

	errCh := make(chan error, 3)

	// Heartbeat & runtime-ready re-register loop
	go func() {
		ticker := time.NewTicker(a.heartbeatInterval)
		defer ticker.Stop()
		lastRuntimeStatus := rtStatus
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-a.runtimeReadyCh:
				newStatus, regErr := sendRegister()
				if regErr != nil {
					errCh <- fmt.Errorf("re-register after runtime ready: %w", regErr)
					return
				}
				lastRuntimeStatus = newStatus
				a.log.Info("re-registered node after runtime became ready", "node_id", a.nodeID, "runtime_status", newStatus)
			case <-ticker.C:
				metrics := CollectHostMetrics(sessionCtx)
				hwSnap, opsSnap, statusSnap, _ := a.buildHardwareAndOperators(sessionCtx)
				if statusSnap == "ready" && lastRuntimeStatus != "ready" {
					if _, regErr := sendRegister(); regErr != nil {
						errCh <- fmt.Errorf("re-register on runtime recovery: %w", regErr)
						return
					}
				}
				lastRuntimeStatus = statusSnap
				if metrics.GetVramTotalMb() == 0 && hwSnap.GetVramTotalMb() > 0 {
					metrics.VramTotalMb = hwSnap.GetVramTotalMb()
					metrics.VramFreeMb = hwSnap.GetVramFreeMb()
				}
				var pipes []*agentv1.RunningPipelineStatus
				if a.runtimeClient != nil {
					pipes = a.runtimeClient.RunningPipelinesSnapshot()
				}
				if err := sendUpstream(&agentv1.AgentUpstream{
					Payload: &agentv1.AgentUpstream_Heartbeat{
						Heartbeat: &agentv1.Heartbeat{
							NodeId:           a.nodeID,
							TimestampMs:      time.Now().UTC().UnixMilli(),
							HostMetrics:      metrics,
							RuntimeStatus:    statusSnap,
							LoadedOperators:  opsSnap,
							RunningPipelines: pipes,
						},
					},
				}); err != nil {
					errCh <- fmt.Errorf("send heartbeat: %w", err)
					return
				}
			}
		}
	}()

	// Live frame batch sender
	go func() {
		liveStream, err := client.StreamLiveFrames(outCtx)
		if err != nil {
			errCh <- fmt.Errorf("open StreamLiveFrames: %w", err)
			return
		}
		for {
			select {
			case <-sessionCtx.Done():
				_, _ = liveStream.CloseAndRecv()
				return
			case first := <-a.liveCh:
				batch := []*agentv1.DetectionFrame{first}
				for i := 0; i < 15; i++ {
					select {
					case f := <-a.liveCh:
						batch = append(batch, f)
					default:
						i = 15
					}
				}
				if err := liveStream.Send(&agentv1.LiveFrameBatch{
					NodeId: a.nodeID,
					Frames: batch,
				}); err != nil {
					errCh <- fmt.Errorf("send LiveFrameBatch: %w", err)
					return
				}
			}
		}
	}()

	// Downstream command receiver
	go func() {
		for {
			msg, err := ctrl.Recv()
			if err != nil {
				if errors.Is(err, io.EOF) {
					errCh <- errors.New("control stream closed by server")
				} else {
					errCh <- fmt.Errorf("recv control command: %w", err)
				}
				return
			}
			if ack := a.ExecuteCommand(sessionCtx, msg); ack != nil {
				if err := sendUpstream(&agentv1.AgentUpstream{
					Payload: &agentv1.AgentUpstream_CommandAck{CommandAck: ack},
				}); err != nil {
					errCh <- fmt.Errorf("send command ack: %w", err)
					return
				}
			}
		}
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

func (a *NodeAgent) outgoingContext(ctx context.Context) context.Context {
	pairs := make([]string, 0, 4)
	if a.agentToken != "" {
		pairs = append(pairs, "x-agent-token", a.agentToken)
	}
	if tid := logger.TraceIDFromContext(ctx); tid != "" {
		pairs = append(pairs, logger.MetadataTraceID, tid)
	}
	if len(pairs) == 0 {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(pairs...))
}

func runtimeResultToAgentFrame(res *runtimev1.PipelineFrameResult) *agentv1.DetectionFrame {
	dets := make([]*agentv1.Detection, 0, len(res.GetDetections()))
	for _, d := range res.GetDetections() {
		attrs := make(map[string]string, len(d.GetAttributes()))
		for k, v := range d.GetAttributes() {
			attrs[k] = v
		}
		var pts []*agentv1.GeometryPoint
		if len(d.GetPoints()) > 0 {
			pts = make([]*agentv1.GeometryPoint, 0, len(d.GetPoints()))
			for _, p := range d.GetPoints() {
				pts = append(pts, &agentv1.GeometryPoint{
					X:     p.GetX(),
					Y:     p.GetY(),
					Score: p.GetScore(),
					Name:  p.GetName(),
				})
			}
		}
		dets = append(dets, &agentv1.Detection{
			Bbox:              append([]float32(nil), d.GetBbox()...),
			Label:             d.GetLabel(),
			Confidence:        d.GetConfidence(),
			TrackId:           d.GetTrackId(),
			IsAbnormal:        d.GetIsAbnormal(),
			Attributes:        attrs,
			PipelineNodeId:    d.GetPipelineNodeId(),
			OperatorVersionId: d.GetOperatorVersionId(),
			GeometryType:      d.GetGeometryType(),
			Points:            pts,
		})
	}
	return &agentv1.DetectionFrame{
		TaskId:        res.GetTaskId(),
		CameraId:      res.GetCameraId(),
		TimestampMs:   res.GetTimestampMs(),
		FrameWidth:    res.GetFrameWidth(),
		FrameHeight:   res.GetFrameHeight(),
		IsHeartbeat:   res.GetIsHeartbeat(),
		Detections:    dets,
		SnapshotJpeg:  res.GetSnapshotJpeg(),
		ConfigVersion: res.GetConfigVersion(),
	}
}

func isAbnormalFrame(f *agentv1.DetectionFrame) bool {
	if f == nil || f.GetIsHeartbeat() {
		return false
	}
	if len(f.GetSnapshotJpeg()) > 0 {
		return true
	}
	for _, d := range f.GetDetections() {
		if d.GetIsAbnormal() {
			return true
		}
	}
	return false
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
