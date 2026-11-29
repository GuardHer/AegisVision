package scheduler

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
)

func TestPlanner_RespectsNodeAutoDeploySwitch(t *testing.T) {
	now := time.Now().UTC()
	camID := uuid.Must(uuid.NewV7())
	opPerson := uuid.Must(uuid.NewV7())
	opHelmet := uuid.Must(uuid.NewV7())

	baseInput := TwoStagePlanInput{
		Now:         now,
		NodeTimeout: 15 * time.Second,
		Cameras: map[uuid.UUID]CameraInfo{
			camID: {ID: camID, StreamPath: "cam_1", SourceURL: "rtsp://127.0.0.1/1", Enabled: true},
		},
		OperatorVersions: map[uuid.UUID]OperatorVersionInfo{
			opPerson: {ID: opPerson, OperatorKey: "person_det", Version: "v1.0.0", Arch: "amd64", Accelerator: "nvidia_cuda", BaseVRAMMB: 400, PerStreamVRAMMB: 24, Status: "active"},
			opHelmet: {ID: opHelmet, OperatorKey: "helmet_cls", Version: "v1.0.0", Arch: "amd64", Accelerator: "nvidia_cuda", BaseVRAMMB: 200, PerStreamVRAMMB: 16, Status: "active"},
		},
		Pipelines: []CameraPipelineInfo{
			{
				CameraID:                   camID,
				RequiredOperatorVersionIDs: []uuid.UUID{opPerson, opHelmet},
				ScheduleMode:               "auto",
				ConfigVersion:              1,
				Enabled:                    true,
			},
		},
		Deployments: []NodeDeploymentInfo{
			{NodeID: "node-1", OperatorVersionID: opPerson, DesiredState: "loaded", ActualState: domain.DeployStateLoaded, DeploySource: "manual"},
		},
	}

	// Case A: auto_deploy_operators = false -> MUST NOT auto-deploy opHelmet; pipeline stays unassigned with readable reason.
	inManual := baseInput
	inManual.Nodes = []NodeInfo{
		{
			NodeID: "node-1", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "nvidia_cuda",
			VRAMTotalMB: 8000, VRAMFreeMB: 4000, MaxVideoStreams: 8, RunningStreams: 0,
			AutoDeployOperators: false, LastHeartbeatAt: now,
		},
	}
	outManual := PlanDeploymentsAndPipelines(inManual)
	if len(outManual.AutoDeployRequests) != 0 {
		t.Fatalf("expected 0 auto-deploy requests when auto_deploy_operators=false, got %d", len(outManual.AutoDeployRequests))
	}
	if len(outManual.Pipelines) != 1 || outManual.Pipelines[0].AssignedNodeID != "" {
		t.Fatalf("expected unassigned pipeline, got %+v", outManual.Pipelines)
	}
	if outManual.Pipelines[0].UnassignedReason == "" {
		t.Fatal("expected readable UnassignedReason listing missing operator")
	}

	// Case B: auto_deploy_operators = true -> triggers auto-deploy for opHelmet and sets pipeline waiting_operators on node-1.
	inAuto := baseInput
	inAuto.Nodes = []NodeInfo{
		{
			NodeID: "node-1", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "nvidia_cuda",
			VRAMTotalMB: 8000, VRAMFreeMB: 4000, MaxVideoStreams: 8, RunningStreams: 0,
			AutoDeployOperators: true, LastHeartbeatAt: now,
		},
	}
	outAuto := PlanDeploymentsAndPipelines(inAuto)
	if len(outAuto.AutoDeployRequests) != 1 || outAuto.AutoDeployRequests[0].OperatorVersionID != opHelmet {
		t.Fatalf("expected 1 auto-deploy request for opHelmet, got %+v", outAuto.AutoDeployRequests)
	}
	if outAuto.Pipelines[0].AssignedNodeID != "node-1" || outAuto.Pipelines[0].TargetState != domain.PipelineStateWaitingOperators {
		t.Fatalf("expected pipeline waiting_operators on node-1, got %+v", outAuto.Pipelines[0])
	}
}

func TestPlanner_VRAMReservationPreventsOvercommitAndBlocksUnloadWhenReferenced(t *testing.T) {
	now := time.Now().UTC()
	op1 := uuid.Must(uuid.NewV7())
	op2 := uuid.Must(uuid.NewV7())
	op3 := uuid.Must(uuid.NewV7())

	out := PlanDeploymentsAndPipelines(TwoStagePlanInput{
		Now:         now,
		NodeTimeout: 15 * time.Second,
		Nodes: []NodeInfo{
			{
				NodeID: "node-1", Status: domain.NodeStatusOnline, Arch: "amd64", Accelerator: "nvidia_cuda",
				VRAMTotalMB: 2000, VRAMFreeMB: 1000, MaxVideoStreams: 8, LastHeartbeatAt: now,
			},
		},
		OperatorVersions: map[uuid.UUID]OperatorVersionInfo{
			op1: {ID: op1, OperatorKey: "op1", Arch: "amd64", Accelerator: "nvidia_cuda", BaseVRAMMB: 600, Status: "active"},
			op2: {ID: op2, OperatorKey: "op2", Arch: "amd64", Accelerator: "nvidia_cuda", BaseVRAMMB: 600, Status: "active"},
			op3: {ID: op3, OperatorKey: "op3", Arch: "amd64", Accelerator: "nvidia_cuda", BaseVRAMMB: 200, Status: "active"},
		},
		Deployments: []NodeDeploymentInfo{
			// 600 * 1.15 = 690MB -> fits in 1000MB free
			{NodeID: "node-1", OperatorVersionID: op1, DesiredState: "loaded", ActualState: domain.DeployStatePending},
			// second 690MB -> 690 + 690 = 1380MB > 1000MB free -> MUST be deferred!
			{NodeID: "node-1", OperatorVersionID: op2, DesiredState: "loaded", ActualState: domain.DeployStatePending},
			// op3 requested unload but ref_count = 2 -> MUST NOT dispatch unload!
			{NodeID: "node-1", OperatorVersionID: op3, DesiredState: "unloaded", ActualState: domain.DeployStateLoaded, RefCount: 2},
		},
	})

	if len(out.DeployActions) != 1 || out.DeployActions[0].OperatorVersionID != op1 {
		t.Fatalf("expected strictly 1 admitted deploy action (op1) under VRAM reservation, got %+v", out.DeployActions)
	}
	if len(out.UnloadActions) != 0 {
		t.Fatalf("expected 0 unload actions while ref_count > 0, got %+v", out.UnloadActions)
	}
}
