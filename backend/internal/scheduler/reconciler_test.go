package scheduler

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/mediamtx"
	platformredis "aegisvision/backend/internal/platform/redis"
)

type memStateStore struct {
	mu           sync.Mutex
	snap         Snapshot
	savedTasks   []ExistingPipelineTaskInfo
	stoppedIDs   []uuid.UUID
	autoDeploys  []AutoDeployRequest
	offlineNodes []string
}

func (m *memStateStore) LoadSnapshot(context.Context) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap, nil
}
func (m *memStateStore) MarkNodeOffline(_ context.Context, nodeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offlineNodes = append(m.offlineNodes, nodeID)
	for i := range m.snap.Nodes {
		if m.snap.Nodes[i].NodeID == nodeID {
			m.snap.Nodes[i].Status = domain.NodeStatusOffline
		}
	}
	return nil
}
func (m *memStateStore) UpdateCameraStatus(context.Context, uuid.UUID, string) error { return nil }
func (m *memStateStore) UpsertAutoDeployment(_ context.Context, nodeID string, opVerID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.autoDeploys = append(m.autoDeploys, AutoDeployRequest{NodeID: nodeID, OperatorVersionID: opVerID})
	return nil
}
func (m *memStateStore) UpdateDeploymentState(context.Context, string, uuid.UUID, string, string) error {
	return nil
}
func (m *memStateStore) UpdateNodeReservedVRAM(context.Context, string, int) error { return nil }
func (m *memStateStore) SavePipelineTaskAssignment(_ context.Context, task ExistingPipelineTaskInfo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.savedTasks = append(m.savedTasks, task)
	updated := false
	for i := range m.snap.Tasks {
		if m.snap.Tasks[i].ID == task.ID {
			m.snap.Tasks[i] = task
			updated = true
			break
		}
	}
	if !updated {
		m.snap.Tasks = append(m.snap.Tasks, task)
	}
	return nil
}
func (m *memStateStore) StopPipelineTask(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stoppedIDs = append(m.stoppedIDs, id)
	return nil
}

type fakeRedisCoord struct{}

func (f *fakeRedisCoord) AcquireSchedulerLeader(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}
func (f *fakeRedisCoord) RenewSchedulerLeader(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}
func (f *fakeRedisCoord) ReleaseSchedulerLeader(context.Context, string) error { return nil }
func (f *fakeRedisCoord) GetAgentRoute(context.Context, string) (string, error) {
	return "ingest-1", nil
}
func (f *fakeRedisCoord) SetStreamToken(context.Context, string, string, platformredis.StreamTokenPayload, time.Duration) error {
	return nil
}

type fakeCommandBus struct {
	mu   sync.Mutex
	cmds []AgentCommandEnvelope
}

func (b *fakeCommandBus) PublishAgentCommand(_ context.Context, _ string, body []byte) error {
	var env AgentCommandEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return err
	}
	b.mu.Lock()
	b.cmds = append(b.cmds, env)
	b.mu.Unlock()
	return nil
}

type fakeMediaMTX struct{}

func (f *fakeMediaMTX) UpsertPath(context.Context, mediamtx.PathSpec) error { return nil }
func (f *fakeMediaMTX) DeletePath(context.Context, string) error            { return nil }
func (f *fakeMediaMTX) ListPathStatuses(context.Context) (map[string]bool, error) {
	return map[string]bool{"cam_1": true}, nil
}
func (f *fakeMediaMTX) BuildAuthorizedRTSPURL(streamPath, token string) string {
	return "rtsp://127.0.0.1:8554/" + streamPath + "?token=" + token
}

func TestReconciler_DispatchesDeployAndUpsertPipelineAndHotUpdates(t *testing.T) {
	now := time.Now().UTC()
	camID := uuid.Must(uuid.NewV7())
	opPerson := uuid.Must(uuid.NewV7())

	state := &memStateStore{
		snap: Snapshot{
			Cameras: []CameraInfo{
				{ID: camID, Name: "Cam 1", StreamPath: "cam_1", SourceURL: "rtsp://src/1", Enabled: true, Status: "online"},
			},
			OperatorVersions: []OperatorVersionInfo{
				{ID: opPerson, OperatorKey: "person_det", Version: "v1.0.0", Arch: "amd64", Accelerator: "cpu", ArtifactSHA256: "abc123", Status: "active"},
			},
			Nodes: []NodeInfo{
				{NodeID: "node-1", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "cpu", MaxVideoStreams: 8, LastHeartbeatAt: now},
			},
			Deployments: []NodeDeploymentInfo{
				{NodeID: "node-1", OperatorVersionID: opPerson, DesiredState: "loaded", ActualState: domain.DeployStateLoaded},
			},
			Pipelines: []CameraPipelineInfo{
				{
					CameraID:                   camID,
					DAGSpec:                    []byte(`{"target_fps":5,"nodes":[{"node_id":"n1"}]}`),
					RequiredOperatorVersionIDs: []uuid.UUID{opPerson},
					ConfigVersion:              1,
					Enabled:                    true,
				},
			},
		},
	}

	bus := &fakeCommandBus{}
	rec := NewReconciler(ReconcilerDeps{
		InstanceID:     "sched-1",
		PublicBaseURL:  "http://127.0.0.1:8081",
		ArtifactSigner: auth.NewEvidenceSigner("0123456789abcdef0123456789abcdef"),
		State:          state,
		Redis:          &fakeRedisCoord{},
		Bus:            bus,
		MediaMTX:       &fakeMediaMTX{},
		NowFunc:        func() time.Time { return now },
	})

	if err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce #1: %v", err)
	}
	if len(bus.cmds) != 1 || bus.cmds[0].CommandType != CmdUpsertPipeline {
		t.Fatalf("expected 1 upsert_pipeline command, got %+v", bus.cmds)
	}

	// Second reconcile with unchanged config_version must emit zero duplicate commands.
	if err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce #2: %v", err)
	}
	if len(bus.cmds) != 1 {
		t.Fatalf("expected no duplicate command when unchanged, got %d", len(bus.cmds))
	}

	// Bump config_version -> dispatches zero-downtime hot-swap UpsertPipeline to same node.
	state.snap.Pipelines[0].ConfigVersion = 2
	if err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce #3: %v", err)
	}
	if len(bus.cmds) != 2 || bus.cmds[1].UpsertPipeline.ConfigVersion != 2 {
		t.Fatalf("expected hot-update upsert_pipeline v2, got %+v", bus.cmds)
	}
}

func TestReconciler_FailoverMigratesTaskWhenNodeTimesOut(t *testing.T) {
	now := time.Now().UTC()
	camID := uuid.Must(uuid.NewV7())
	taskID := uuid.Must(uuid.NewV7())
	opPerson := uuid.Must(uuid.NewV7())

	state := &memStateStore{
		snap: Snapshot{
			Cameras: []CameraInfo{
				{ID: camID, Name: "Cam HA", StreamPath: "cam_1", SourceURL: "rtsp://src/1", Enabled: true, Status: "online"},
			},
			OperatorVersions: []OperatorVersionInfo{
				{ID: opPerson, OperatorKey: "person_det", Version: "v1.0.0", Arch: "amd64", Accelerator: "cpu", ArtifactSHA256: "abc123", Status: "active"},
			},
			Nodes: []NodeInfo{
				{NodeID: "node-a", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "cpu", MaxVideoStreams: 8, LastHeartbeatAt: now.Add(-2 * time.Minute)},
				{NodeID: "node-b", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "cpu", MaxVideoStreams: 8, LastHeartbeatAt: now},
			},
			Deployments: []NodeDeploymentInfo{
				{NodeID: "node-a", OperatorVersionID: opPerson, DesiredState: "loaded", ActualState: domain.DeployStateLoaded},
				{NodeID: "node-b", OperatorVersionID: opPerson, DesiredState: "loaded", ActualState: domain.DeployStateLoaded},
			},
			Pipelines: []CameraPipelineInfo{
				{
					CameraID:                   camID,
					DAGSpec:                    []byte(`{"target_fps":5,"nodes":[{"node_id":"n1"}]}`),
					RequiredOperatorVersionIDs: []uuid.UUID{opPerson},
					ConfigVersion:              1,
					Enabled:                    true,
				},
			},
			Tasks: []ExistingPipelineTaskInfo{
				{
					ID:             taskID,
					CameraID:       camID,
					AssignedNodeID: "node-a",
					DesiredState:   "running",
					ActualState:    "running",
					ConfigVersion:  1,
					LeaseID:        uuid.NullUUID{UUID: uuid.Must(uuid.NewV7()), Valid: true},
				},
			},
		},
	}

	bus := &fakeCommandBus{}
	rec := NewReconciler(ReconcilerDeps{
		InstanceID:     "sched-ha-1",
		PublicBaseURL:  "http://192.168.10.100",
		ArtifactSigner: auth.NewEvidenceSigner("0123456789abcdef0123456789abcdef"),
		State:          state,
		Redis:          &fakeRedisCoord{},
		Bus:            bus,
		MediaMTX:       &fakeMediaMTX{},
		NodeTimeout:    30 * time.Second,
		NowFunc:        func() time.Time { return now },
	})

	if err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce failover: %v", err)
	}

	if len(state.offlineNodes) != 1 || state.offlineNodes[0] != "node-a" {
		t.Fatalf("expected node-a marked offline, got %+v", state.offlineNodes)
	}

	migrated := false
	for _, task := range state.savedTasks {
		if task.CameraID == camID && task.AssignedNodeID == "node-b" {
			migrated = true
			break
		}
	}
	if !migrated {
		t.Fatalf("expected camera task migrated to node-b, savedTasks=%+v", state.savedTasks)
	}

	dispatchedToB := false
	for _, cmd := range bus.cmds {
		if cmd.CommandType == CmdUpsertPipeline && cmd.NodeID == "node-b" {
			dispatchedToB = true
			break
		}
	}
	if !dispatchedToB {
		t.Fatalf("expected upsert_pipeline dispatched to node-b, cmds=%+v", bus.cmds)
	}
}
