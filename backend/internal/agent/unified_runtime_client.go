package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
	runtimev1 "aegisvision/backend/gen/go/runtime/v1"
)

// ResultHandler processes frame results emitted by the single local UnifiedOperatorRuntime.
type ResultHandler func(ctx context.Context, res *runtimev1.PipelineFrameResult)

// UnifiedRuntimeClient manages gRPC communication with the single persistent local operator runtime,
// tracks loaded operators and active pipelines for replay on runtime restart, and pumps StreamResults.
type UnifiedRuntimeClient struct {
	addr  string
	cache *OperatorCache
	log   *slog.Logger

	mu             sync.Mutex
	conn           *grpc.ClientConn
	client         runtimev1.UnifiedOperatorRuntimeClient
	handler        ResultHandler
	onReady        func()
	desiredOps     map[string]string // operator_version_id -> local package_dir
	activePipes    map[string]*runtimev1.UpsertPipelineRequest
	pipeStates     map[string]*agentv1.RunningPipelineStatus
	streamCancel   context.CancelFunc
	streamStarted  bool
	runtimeHealthy bool
}

// NewUnifiedRuntimeClient creates a proxy client for the local UnifiedOperatorRuntime.
func NewUnifiedRuntimeClient(addr string, cache *OperatorCache, log *slog.Logger) *UnifiedRuntimeClient {
	if log == nil {
		log = slog.Default()
	}
	return &UnifiedRuntimeClient{
		addr:        addr,
		cache:       cache,
		log:         log,
		desiredOps:  make(map[string]string),
		activePipes: make(map[string]*runtimev1.UpsertPipelineRequest),
		pipeStates:  make(map[string]*agentv1.RunningPipelineStatus),
	}
}

// SetResultHandler registers the callback for streamed frame results.
func (c *UnifiedRuntimeClient) SetResultHandler(h ResultHandler) {
	c.mu.Lock()
	c.handler = h
	c.mu.Unlock()
}

// SetOnReadyHandler registers a callback invoked whenever the local runtime transitions to ready
// (including initial connect after Agent startup and reconnect after Runtime restart).
func (c *UnifiedRuntimeClient) SetOnReadyHandler(fn func()) {
	c.mu.Lock()
	c.onReady = fn
	c.mu.Unlock()
}

func (c *UnifiedRuntimeClient) ensureClient() (runtimev1.UnifiedOperatorRuntimeClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil {
		return c.client, nil
	}
	if c.addr == "" {
		return nil, fmt.Errorf("runtime_addr is empty")
	}
	conn, err := grpc.NewClient(
		c.addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  500 * time.Millisecond,
				Multiplier: 1.5,
				Jitter:     0.2,
				MaxDelay:   3 * time.Second,
			},
			MinConnectTimeout: 2 * time.Second,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                10 * time.Second,
			Timeout:             3 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("dial unified runtime %q: %w", c.addr, err)
	}
	c.conn = conn
	c.client = runtimev1.NewUnifiedOperatorRuntimeClient(conn)
	return c.client, nil
}

// resetClient tears down a broken gRPC channel so the next probe immediately dials fresh.
func (c *UnifiedRuntimeClient) resetClient() {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.client = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// StartResultStream launches a background goroutine pumping StreamResults with reconnect & replay.
func (c *UnifiedRuntimeClient) StartResultStream(ctx context.Context) {
	c.mu.Lock()
	if c.streamStarted {
		c.mu.Unlock()
		return
	}
	streamCtx, cancel := context.WithCancel(ctx)
	c.streamCancel = cancel
	c.streamStarted = true
	c.mu.Unlock()

	go c.pumpResults(streamCtx)
}

func (c *UnifiedRuntimeClient) pumpResults(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		cli, err := c.ensureClient()
		if err != nil {
			c.setHealthy(false)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			continue
		}

		// Verify health and replay cached operators/pipelines if runtime restarted cleanly.
		hCtx, hCancel := context.WithTimeout(ctx, 3*time.Second)
		health, err := cli.Health(hCtx, &runtimev1.HealthRequest{})
		hCancel()
		if err != nil || !health.GetReady() {
			c.setHealthy(false)
			c.resetClient()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 3*time.Second {
				backoff += 500 * time.Millisecond
			}
			continue
		}

		wasUnhealthy := !c.setHealthy(true)
		if wasUnhealthy {
			c.log.Info("connected to local unified runtime", "addr", c.addr)
			c.replayDesiredState(ctx, cli)
			c.mu.Lock()
			cb := c.onReady
			c.mu.Unlock()
			if cb != nil {
				cb()
			}
		}
		backoff = time.Second

		stream, err := cli.StreamResults(ctx, &runtimev1.StreamResultsRequest{})
		if err != nil {
			c.setHealthy(false)
			c.resetClient()
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}

		for {
			res, err := stream.Recv()
			if err != nil {
				if !isContextCanceled(err) && !errors.Is(err, io.EOF) {
					c.log.Warn("unified runtime StreamResults ended", "err", err)
				}
				c.setHealthy(false)
				c.resetClient()
				break
			}
			c.mu.Lock()
			h := c.handler
			c.mu.Unlock()
			if h != nil {
				h(ctx, res)
			}
		}
	}
}

func (c *UnifiedRuntimeClient) setHealthy(v bool) bool {
	c.mu.Lock()
	prev := c.runtimeHealthy
	c.runtimeHealthy = v
	c.mu.Unlock()
	return prev
}

func (c *UnifiedRuntimeClient) replayDesiredState(ctx context.Context, cli runtimev1.UnifiedOperatorRuntimeClient) {
	c.mu.Lock()
	ops := make(map[string]string, len(c.desiredOps))
	for k, v := range c.desiredOps {
		ops[k] = v
	}
	pipes := make([]*runtimev1.UpsertPipelineRequest, 0, len(c.activePipes))
	for _, p := range c.activePipes {
		pipes = append(pipes, p)
	}
	c.mu.Unlock()

	for vid, dir := range ops {
		rCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := cli.LoadOperator(rCtx, &runtimev1.LoadOperatorRequest{
			OperatorVersionId: vid,
			PackageDir:        dir,
		})
		cancel()
		if err != nil {
			c.log.Warn("replay LoadOperator failed", "operator_version_id", vid, "err", err)
		}
	}
	for _, p := range pipes {
		rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := cli.UpsertPipeline(rCtx, p)
		cancel()
		if err != nil {
			c.log.Warn("replay UpsertPipeline failed", "camera_id", p.GetCameraId(), "err", err)
		}
	}
}

// Health queries the local runtime's Health RPC.
func (c *UnifiedRuntimeClient) Health(ctx context.Context) (*runtimev1.HealthResponse, error) {
	cli, err := c.ensureClient()
	if err != nil {
		return nil, err
	}
	return cli.Health(ctx, &runtimev1.HealthRequest{})
}

// DeployOperator downloads/verifies the operator archive via OperatorCache and calls LoadOperator.
func (c *UnifiedRuntimeClient) DeployOperator(ctx context.Context, cmd *agentv1.DeployOperatorCommand) (int32, error) {
	if c.cache == nil {
		return 0, fmt.Errorf("operator cache not configured")
	}
	localDir, err := c.cache.EnsureDownloaded(ctx, cmd.GetOperatorVersionId(), cmd.GetDownloadUrl(), cmd.GetSha256())
	if err != nil {
		return 0, err
	}
	cli, err := c.ensureClient()
	if err != nil {
		return 0, err
	}
	resp, err := cli.LoadOperator(ctx, &runtimev1.LoadOperatorRequest{
		OperatorVersionId: cmd.GetOperatorVersionId(),
		PackageDir:        localDir,
	})
	if err != nil {
		return 0, err
	}
	if !resp.GetAccepted() {
		return 0, fmt.Errorf("runtime rejected operator load: %s", resp.GetErrorMessage())
	}
	c.mu.Lock()
	c.desiredOps[cmd.GetOperatorVersionId()] = localDir
	c.mu.Unlock()
	return resp.GetActualVramMb(), nil
}

// UnloadOperator invokes UnloadOperator on the local runtime.
func (c *UnifiedRuntimeClient) UnloadOperator(ctx context.Context, cmd *agentv1.UnloadOperatorCommand) error {
	cli, err := c.ensureClient()
	if err != nil {
		return err
	}
	resp, err := cli.UnloadOperator(ctx, &runtimev1.UnloadOperatorRequest{
		OperatorVersionId: cmd.GetOperatorVersionId(),
	})
	if err != nil {
		return err
	}
	if !resp.GetAccepted() {
		return fmt.Errorf("runtime rejected operator unload: %s", resp.GetErrorMessage())
	}
	c.mu.Lock()
	delete(c.desiredOps, cmd.GetOperatorVersionId())
	c.mu.Unlock()
	return nil
}

// UpsertPipeline forwards a single-camera DAG specification to the local runtime.
func (c *UnifiedRuntimeClient) UpsertPipeline(ctx context.Context, cmd *agentv1.UpsertPipelineCommand) error {
	cli, err := c.ensureClient()
	if err != nil {
		return err
	}
	req := agentPipelineCmdToRuntimeReq(cmd)
	resp, err := cli.UpsertPipeline(ctx, req)
	if err != nil {
		return err
	}
	if !resp.GetAccepted() {
		return fmt.Errorf("runtime rejected pipeline upsert: %s", resp.GetErrorMessage())
	}
	c.mu.Lock()
	c.activePipes[cmd.GetCameraId()] = req
	c.pipeStates[cmd.GetCameraId()] = &agentv1.RunningPipelineStatus{
		TaskId:        cmd.GetTaskId(),
		CameraId:      cmd.GetCameraId(),
		ActualState:   "running",
		ConfigVersion: cmd.GetConfigVersion(),
	}
	c.mu.Unlock()
	return nil
}

// RemovePipeline stops a camera pipeline on the local runtime.
func (c *UnifiedRuntimeClient) RemovePipeline(ctx context.Context, cmd *agentv1.RemovePipelineCommand) error {
	cli, err := c.ensureClient()
	if err != nil {
		return err
	}
	resp, err := cli.RemovePipeline(ctx, &runtimev1.RemovePipelineRequest{
		TaskId:   cmd.GetTaskId(),
		CameraId: cmd.GetCameraId(),
		Reason:   cmd.GetReason(),
	})
	if err != nil {
		return err
	}
	if !resp.GetAccepted() {
		return fmt.Errorf("runtime rejected pipeline remove: %s", resp.GetErrorMessage())
	}
	c.mu.Lock()
	delete(c.activePipes, cmd.GetCameraId())
	delete(c.pipeStates, cmd.GetCameraId())
	c.mu.Unlock()
	return nil
}

// RenewLease refreshes the lease and optional RTSP URL token on the local runtime.
func (c *UnifiedRuntimeClient) RenewLease(ctx context.Context, cmd *agentv1.RenewLeaseCommand) error {
	cli, err := c.ensureClient()
	if err != nil {
		return err
	}
	resp, err := cli.RenewLease(ctx, &runtimev1.RenewLeaseRequest{
		TaskId:             cmd.GetTaskId(),
		CameraId:           cmd.GetCameraId(),
		LeaseId:            cmd.GetLeaseId(),
		LeaseTtlSeconds:    cmd.GetLeaseTtlSeconds(),
		RefreshedStreamUrl: cmd.GetRefreshedStreamUrl(),
	})
	if err != nil {
		return err
	}
	if !resp.GetAccepted() {
		return fmt.Errorf("runtime rejected lease renew: %s", resp.GetErrorMessage())
	}
	return nil
}

// ListLoadedOperators queries the local runtime for currently loaded operators and ref counts.
func (c *UnifiedRuntimeClient) ListLoadedOperators(ctx context.Context) ([]*agentv1.LoadedOperatorStatus, error) {
	cli, err := c.ensureClient()
	if err != nil {
		return nil, err
	}
	resp, err := cli.ListOperators(ctx, &runtimev1.ListOperatorsRequest{})
	if err != nil {
		return nil, err
	}
	out := make([]*agentv1.LoadedOperatorStatus, 0, len(resp.GetOperators()))
	for _, op := range resp.GetOperators() {
		out = append(out, &agentv1.LoadedOperatorStatus{
			OperatorVersionId: op.GetOperatorVersionId(),
			OperatorKey:       op.GetOperatorKey(),
			Version:           op.GetVersion(),
			State:             op.GetState(),
			ActualVramMb:      op.GetActualVramMb(),
			RefCount:          op.GetRefCount(),
			ErrorMessage:      op.GetErrorMessage(),
		})
	}
	return out, nil
}

// RunningPipelinesSnapshot returns a snapshot of currently tracked active pipelines.
func (c *UnifiedRuntimeClient) RunningPipelinesSnapshot() []*agentv1.RunningPipelineStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*agentv1.RunningPipelineStatus, 0, len(c.pipeStates))
	for _, st := range c.pipeStates {
		out = append(out, &agentv1.RunningPipelineStatus{
			TaskId:        st.GetTaskId(),
			CameraId:      st.GetCameraId(),
			ActualState:   st.GetActualState(),
			ConfigVersion: st.GetConfigVersion(),
			ErrorMessage:  st.GetErrorMessage(),
		})
	}
	return out
}

// Close shuts down the background stream pump and gRPC connection.
func (c *UnifiedRuntimeClient) Close() {
	c.mu.Lock()
	cancel := c.streamCancel
	conn := c.conn
	c.streamCancel = nil
	c.streamStarted = false
	c.conn = nil
	c.client = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

func agentPipelineCmdToRuntimeReq(cmd *agentv1.UpsertPipelineCommand) *runtimev1.UpsertPipelineRequest {
	dag := cmd.GetDag()
	rtROIs := make([]*runtimev1.RuntimeROI, 0, len(dag.GetRois()))
	for _, r := range dag.GetRois() {
		pts := make([]*runtimev1.RuntimePoint, 0, len(r.GetPoints()))
		for _, p := range r.GetPoints() {
			pts = append(pts, &runtimev1.RuntimePoint{X: p.GetX(), Y: p.GetY()})
		}
		rtROIs = append(rtROIs, &runtimev1.RuntimeROI{
			RoiId:   r.GetRoiId(),
			Name:    r.GetName(),
			RoiType: r.GetRoiType(),
			Points:  pts,
		})
	}
	rtNodes := make([]*runtimev1.RuntimeDAGNode, 0, len(dag.GetNodes()))
	for _, n := range dag.GetNodes() {
		rtNodes = append(rtNodes, &runtimev1.RuntimeDAGNode{
			NodeId:            n.GetNodeId(),
			OperatorVersionId: n.GetOperatorVersionId(),
			ParamsJson:        n.GetParamsJson(),
			RoiIds:            append([]string(nil), n.GetRoiIds()...),
			MinConfidence:     n.GetMinConfidence(),
			MaxFps:            n.GetMaxFps(),
			EmitOutput:        n.GetEmitOutput(),
		})
	}
	rtEdges := make([]*runtimev1.RuntimeDAGEdge, 0, len(dag.GetEdges()))
	for _, e := range dag.GetEdges() {
		rtEdges = append(rtEdges, &runtimev1.RuntimeDAGEdge{
			FromNodeId:   e.GetFromNodeId(),
			FromPort:     e.GetFromPort(),
			ToNodeId:     e.GetToNodeId(),
			ToPort:       e.GetToPort(),
			FilterLabels: append([]string(nil), e.GetFilterLabels()...),
		})
	}
	return &runtimev1.UpsertPipelineRequest{
		TaskId:          cmd.GetTaskId(),
		CameraId:        cmd.GetCameraId(),
		StreamUrl:       cmd.GetStreamUrl(),
		StreamProtocol:  cmd.GetStreamProtocol(),
		LeaseId:         cmd.GetLeaseId(),
		LeaseTtlSeconds: cmd.GetLeaseTtlSeconds(),
		ConfigVersion:   cmd.GetConfigVersion(),
		Dag: &runtimev1.RuntimePipelineDAG{
			TargetFps: dag.GetTargetFps(),
			Rois:      rtROIs,
			Nodes:     rtNodes,
			Edges:     rtEdges,
		},
	}
}

func isContextCanceled(err error) bool {
	return err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}
