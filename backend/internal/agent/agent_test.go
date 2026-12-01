package agent

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
	runtimev1 "aegisvision/backend/gen/go/runtime/v1"
)

type fakeUnifiedRuntimeServer struct {
	runtimev1.UnimplementedUnifiedOperatorRuntimeServer

	mu            sync.Mutex
	loadedOps     map[string]string
	pipelines     map[string]*runtimev1.UpsertPipelineRequest
	unloadedOps   []string
	resultCh      chan *runtimev1.PipelineFrameResult
	rejectUnload  bool
}

func newFakeUnifiedRuntimeServer() *fakeUnifiedRuntimeServer {
	return &fakeUnifiedRuntimeServer{
		loadedOps: make(map[string]string),
		pipelines: make(map[string]*runtimev1.UpsertPipelineRequest),
		resultCh:  make(chan *runtimev1.PipelineFrameResult, 16),
	}
}

func (f *fakeUnifiedRuntimeServer) Health(ctx context.Context, _ *runtimev1.HealthRequest) (*runtimev1.HealthResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &runtimev1.HealthResponse{
		Ready:           true,
		RuntimeVersion:  "2.0.0-test",
		ActivePipelines: int32(len(f.pipelines)),
		LoadedOperators: int32(len(f.loadedOps)),
		Hardware: &runtimev1.RuntimeHardwareProfile{
			Arch:              "amd64",
			Accelerator:       "nvidia_cuda",
			GpuModel:          "NVIDIA L4",
			RuntimeApiVersion: "1.0",
			VramTotalMb:       24576,
			VramFreeMb:        20000,
			MaxVideoStreams:   16,
		},
	}, nil
}

func (f *fakeUnifiedRuntimeServer) LoadOperator(ctx context.Context, req *runtimev1.LoadOperatorRequest) (*runtimev1.LoadOperatorResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadedOps[req.GetOperatorVersionId()] = req.GetPackageDir()
	return &runtimev1.LoadOperatorResponse{Accepted: true, ActualVramMb: 380}, nil
}

func (f *fakeUnifiedRuntimeServer) UnloadOperator(ctx context.Context, req *runtimev1.UnloadOperatorRequest) (*runtimev1.UnloadOperatorResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectUnload {
		return &runtimev1.UnloadOperatorResponse{Accepted: false, ErrorMessage: "in use"}, nil
	}
	delete(f.loadedOps, req.GetOperatorVersionId())
	f.unloadedOps = append(f.unloadedOps, req.GetOperatorVersionId())
	return &runtimev1.UnloadOperatorResponse{Accepted: true}, nil
}

func (f *fakeUnifiedRuntimeServer) ListOperators(ctx context.Context, _ *runtimev1.ListOperatorsRequest) (*runtimev1.ListOperatorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*runtimev1.RuntimeOperatorInfo, 0, len(f.loadedOps))
	for vid := range f.loadedOps {
		out = append(out, &runtimev1.RuntimeOperatorInfo{
			OperatorVersionId: vid,
			State:             "loaded",
			ActualVramMb:      380,
		})
	}
	return &runtimev1.ListOperatorsResponse{Operators: out}, nil
}

func (f *fakeUnifiedRuntimeServer) UpsertPipeline(ctx context.Context, req *runtimev1.UpsertPipelineRequest) (*runtimev1.UpsertPipelineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pipelines[req.GetCameraId()] = req
	return &runtimev1.UpsertPipelineResponse{Accepted: true}, nil
}

func (f *fakeUnifiedRuntimeServer) RemovePipeline(ctx context.Context, req *runtimev1.RemovePipelineRequest) (*runtimev1.RemovePipelineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.pipelines, req.GetCameraId())
	return &runtimev1.RemovePipelineResponse{Accepted: true}, nil
}

func (f *fakeUnifiedRuntimeServer) RenewLease(ctx context.Context, req *runtimev1.RenewLeaseRequest) (*runtimev1.RenewLeaseResponse, error) {
	return &runtimev1.RenewLeaseResponse{Accepted: true}, nil
}

func (f *fakeUnifiedRuntimeServer) StreamResults(_ *runtimev1.StreamResultsRequest, stream runtimev1.UnifiedOperatorRuntime_StreamResultsServer) error {
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case res := <-f.resultCh:
			if err := stream.Send(res); err != nil {
				return err
			}
		}
	}
}

func startFakeRuntime(t *testing.T, srv *fakeUnifiedRuntimeServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	runtimev1.RegisterUnifiedOperatorRuntimeServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() { gs.Stop(); _ = lis.Close() })
	return lis.Addr().String()
}

func TestNodeAgent_DeployOperatorAndUpsertPipelineAndOfflineBufferSplit(t *testing.T) {
	fakeRT := newFakeUnifiedRuntimeServer()
	rtAddr := startFakeRuntime(t, fakeRT)

	archiveBytes, sha := makeTestOpArchive(t, map[string]string{
		"operator.yaml": "operator_key: person_det\n",
		"op.py":         "pass\n",
	}, "")
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveBytes)
	}))
	defer httpSrv.Close()

	cache, err := NewOperatorCache(t.TempDir())
	if err != nil {
		t.Fatalf("NewOperatorCache: %v", err)
	}
	buf, err := NewLocalBuffer(filepath.Join(t.TempDir(), "buf.sqlite"))
	if err != nil {
		t.Fatalf("NewLocalBuffer: %v", err)
	}
	t.Cleanup(func() { _ = buf.Close() })

	rtClient := NewUnifiedRuntimeClient(rtAddr, cache, nil)
	t.Cleanup(rtClient.Close)

	na := NewNodeAgent(NodeAgentDeps{
		NodeID:        "node-1",
		Hostname:      "gpu-01",
		IPAddr:        "127.0.0.1",
		MaxStreams:    16,
		RuntimeClient: rtClient,
		Buffer:        buf,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. DeployOperator downloads archive, verifies sha256, and invokes LoadOperator on local Runtime.
	ack := na.ExecuteCommand(ctx, &agentv1.PlatformDownstream{
		Payload: &agentv1.PlatformDownstream_DeployOperator{
			DeployOperator: &agentv1.DeployOperatorCommand{
				CommandId:         "cmd-deploy-1",
				OperatorVersionId: "ver-person-1",
				OperatorKey:       "person_det",
				Version:           "v1.0.0",
				DownloadUrl:       httpSrv.URL + "/person_det.aegisop.tar.gz",
				Sha256:            sha,
			},
		},
	})
	if !ack.GetAccepted() || ack.GetActualVramMb() != 380 {
		t.Fatalf("expected accepted deploy ack with vram=380, got %+v", ack)
	}

	// 2. UpsertPipeline forwards DAG to local Runtime.
	ack2 := na.ExecuteCommand(ctx, &agentv1.PlatformDownstream{
		Payload: &agentv1.PlatformDownstream_UpsertPipeline{
			UpsertPipeline: &agentv1.UpsertPipelineCommand{
				CommandId:       "cmd-pipe-1",
				TaskId:          "task-1",
				CameraId:        "cam-1",
				StreamUrl:       "rtsp://127.0.0.1/cam1",
				StreamProtocol:  "rtsp",
				LeaseId:         "lease-1",
				LeaseTtlSeconds: 30,
				ConfigVersion:   1,
				Dag: &agentv1.PipelineDAGSpec{
					TargetFps: 5,
					Nodes: []*agentv1.DAGNodeSpec{
						{NodeId: "n_person", OperatorVersionId: "ver-person-1", EmitOutput: true},
					},
				},
			},
		},
	})
	if !ack2.GetAccepted() {
		t.Fatalf("expected accepted upsert pipeline ack, got %+v", ack2)
	}

	// 3. Offline split-forwarding: normal frames drop in memory, abnormal frames persist to SQLite WAL.
	na.HandleRuntimeResult(ctx, &runtimev1.PipelineFrameResult{
		TaskId:      "task-1",
		CameraId:    "cam-1",
		TimestampMs: time.Now().UnixMilli(),
		Detections: []*runtimev1.RuntimeDetection{
			{Label: "person", Confidence: 0.9, IsAbnormal: false, PipelineNodeId: "n_person"},
		},
	})
	na.HandleRuntimeResult(ctx, &runtimev1.PipelineFrameResult{
		TaskId:      "task-1",
		CameraId:    "cam-1",
		TimestampMs: time.Now().UnixMilli(),
		Detections: []*runtimev1.RuntimeDetection{
			{Label: "no_helmet", Confidence: 0.92, IsAbnormal: true, PipelineNodeId: "n_helmet"},
		},
		SnapshotJpeg: []byte("jpeg"),
	})

	buffered, err := buf.PeekBatch(ctx, 10)
	if err != nil {
		t.Fatalf("PeekBatch: %v", err)
	}
	if len(buffered) != 1 || buffered[0].GetFrame().GetDetections()[0].GetLabel() != "no_helmet" {
		t.Fatalf("expected strictly 1 abnormal frame buffered offline, got %d", len(buffered))
	}
}

func TestUnifiedRuntimeClientReconnectsAndReplaysAfterRestart(t *testing.T) {
	// Start runtime instance #1 on a fixed local TCP port.
	lis1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 1: %v", err)
	}
	addr := lis1.Addr().String()
	fake1 := newFakeUnifiedRuntimeServer()
	srv1 := grpc.NewServer()
	runtimev1.RegisterUnifiedOperatorRuntimeServer(srv1, fake1)
	go func() { _ = srv1.Serve(lis1) }()

	cache, err := NewOperatorCache(t.TempDir())
	if err != nil {
		t.Fatalf("NewOperatorCache: %v", err)
	}
	rtClient := NewUnifiedRuntimeClient(addr, cache, nil)
	defer rtClient.Close()

	readyCh := make(chan struct{}, 4)
	rtClient.SetOnReadyHandler(func() {
		select {
		case readyCh <- struct{}{}:
		default:
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rtClient.StartResultStream(ctx)

	// Wait for initial connection.
	select {
	case <-readyCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for initial runtime ready")
	}

	// Register a pipeline & desired operator on instance #1.
	rtClient.mu.Lock()
	rtClient.desiredOps["ver-op-1"] = "/tmp/op1"
	rtClient.mu.Unlock()
	if err := rtClient.UpsertPipeline(ctx, &agentv1.UpsertPipelineCommand{
		TaskId:         "task-1",
		CameraId:       "cam-1",
		StreamUrl:      "rtsp://127.0.0.1/cam1",
		StreamProtocol: "rtsp",
		LeaseId:        "lease-1",
		Dag:            &agentv1.PipelineDAGSpec{TargetFps: 5},
	}); err != nil {
		t.Fatalf("UpsertPipeline on instance 1: %v", err)
	}

	// Stop runtime instance #1 to simulate crash/restart.
	srv1.Stop()
	_ = lis1.Close()

	// Wait briefly, then start a brand-new runtime instance #2 on the exact same address.
	time.Sleep(300 * time.Millisecond)
	lis2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen 2 on %s: %v", addr, err)
	}
	fake2 := newFakeUnifiedRuntimeServer()
	srv2 := grpc.NewServer()
	runtimev1.RegisterUnifiedOperatorRuntimeServer(srv2, fake2)
	go func() { _ = srv2.Serve(lis2) }()
	defer srv2.Stop()

	// Expect automatic reconnect + onReady callback + replay of desiredOps and activePipes on instance #2.
	select {
	case <-readyCh:
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for reconnect after runtime restart")
	}

	fake2.mu.Lock()
	_, opReplayed := fake2.loadedOps["ver-op-1"]
	_, pipeReplayed := fake2.pipelines["cam-1"]
	fake2.mu.Unlock()
	if !opReplayed || !pipeReplayed {
		t.Fatalf("expected operator and pipeline replayed after restart; op=%v pipe=%v", opReplayed, pipeReplayed)
	}
}
