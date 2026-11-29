package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

// PostgresStateStore adapts postgres.Store to scheduler.StateStore.
type PostgresStateStore struct {
	store *postgres.Store
}

// NewPostgresStateStore constructs a PostgreSQL-backed StateStore for aegis-scheduler.
func NewPostgresStateStore(store *postgres.Store) *PostgresStateStore {
	return &PostgresStateStore{store: store}
}

// LoadSnapshot loads cameras, ROIs, operator versions, nodes, deployments, pipelines, and running tasks.
func (p *PostgresStateStore) LoadSnapshot(ctx context.Context) (Snapshot, error) {
	q := p.store.Queries()

	cams, err := q.ListCameras(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list cameras: %w", err)
	}
	ops, err := q.ListOperators(ctx, pgtype.Text{})
	if err != nil {
		return Snapshot{}, fmt.Errorf("list operators: %w", err)
	}
	opByID := make(map[uuid.UUID]sqlcgen.Operator, len(ops))
	for _, o := range ops {
		opByID[o.ID] = o
	}
	vers, err := q.ListAllOperatorVersions(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list operator versions: %w", err)
	}
	nodes, err := q.ListAgentNodes(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list agent nodes: %w", err)
	}
	deps, err := q.ListAllNodeOperatorDeployments(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list node operator deployments: %w", err)
	}
	pipes, err := q.ListEnabledCameraPipelines(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list enabled camera pipelines: %w", err)
	}
	tasks, err := q.ListRunningCameraPipelineTasks(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list running pipeline tasks: %w", err)
	}

	snap := Snapshot{
		Cameras:          make([]CameraInfo, 0, len(cams)),
		ROIs:             make([]ROIInfo, 0),
		OperatorVersions: make([]OperatorVersionInfo, 0, len(vers)),
		Nodes:            make([]NodeInfo, 0, len(nodes)),
		Deployments:      make([]NodeDeploymentInfo, 0, len(deps)),
		Pipelines:        make([]CameraPipelineInfo, 0, len(pipes)),
		Tasks:            make([]ExistingPipelineTaskInfo, 0, len(tasks)),
	}

	for _, c := range cams {
		snap.Cameras = append(snap.Cameras, CameraInfo{
			ID:           c.ID,
			Name:         c.Name,
			StreamPath:   c.StreamPath,
			SourceURL:    c.RtspUrl,
			SubStreamURL: c.SubStreamUrl,
			Status:       c.Status,
			Enabled:      c.Enabled,
		})
		rois, roiErr := q.ListCameraROIsByCamera(ctx, c.ID)
		if roiErr != nil {
			return Snapshot{}, fmt.Errorf("list camera rois for %s: %w", c.ID, roiErr)
		}
		for _, r := range rois {
			snap.ROIs = append(snap.ROIs, ROIInfo{
				ID:       r.ID,
				CameraID: r.CameraID,
				Name:     r.Name,
				ROIType:  r.RoiType,
				Points:   r.Points,
				Enabled:  r.Enabled,
			})
		}
	}

	for _, v := range vers {
		parent := opByID[v.OperatorID]
		snap.OperatorVersions = append(snap.OperatorVersions, OperatorVersionInfo{
			ID:                v.ID,
			OperatorID:        v.OperatorID,
			OperatorKey:       parent.OperatorKey,
			OperatorName:      parent.Name,
			Version:           v.Version,
			Arch:              v.Arch,
			Accelerator:       v.Accelerator,
			RuntimeAPIVersion: v.RuntimeApiVersion,
			ArtifactObjectKey: v.ArtifactObjectKey,
			ArtifactSHA256:    v.ArtifactSha256,
			BaseVRAMMB:        int(v.BaseVramMb),
			PerStreamVRAMMB:   int(v.PerStreamVramMb),
			Status:            v.Status,
		})
	}

	for _, n := range nodes {
		var hb time.Time
		if n.LastHeartbeatAt != nil {
			hb = *n.LastHeartbeatAt
		}
		snap.Nodes = append(snap.Nodes, NodeInfo{
			NodeID:              n.NodeID,
			Status:              n.Status,
			Arch:                n.Arch,
			Accelerator:         n.Accelerator,
			RuntimeAPIVersion:   n.RuntimeApiVersion,
			RuntimeStatus:       n.RuntimeStatus,
			VRAMTotalMB:         int(n.VramTotalMb),
			VRAMFreeMB:          int(n.VramFreeMb),
			VRAMReservedMB:      int(n.VramReservedMb),
			MaxVideoStreams:     int(n.MaxVideoStreams),
			RunningStreams:      int(n.RunningStreams),
			AutoDeployOperators: n.AutoDeployOperators,
			LastHeartbeatAt:     hb,
		})
	}

	for _, d := range deps {
		snap.Deployments = append(snap.Deployments, NodeDeploymentInfo{
			ID:                d.ID,
			NodeID:            d.NodeID,
			OperatorVersionID: d.OperatorVersionID,
			DesiredState:      d.DesiredState,
			ActualState:       d.ActualState,
			DeploySource:      d.DeploySource,
			RefCount:          int(d.RefCount),
			ActualVRAMMB:      int(d.ActualVramMb),
			ErrorMessage:      d.ErrorMessage,
		})
	}

	for _, pipe := range pipes {
		snap.Pipelines = append(snap.Pipelines, CameraPipelineInfo{
			CameraID:                   pipe.CameraID,
			Mode:                       pipe.Mode,
			DAGSpec:                    pipe.DagSpec,
			RequiredOperatorVersionIDs: pipe.RequiredOperatorVersionIds,
			ScheduleMode:               pipe.ScheduleMode,
			PinnedNodeID:               pipe.PinnedNodeID.String,
			ConfigVersion:              pipe.ConfigVersion,
			Enabled:                    pipe.Enabled,
		})
	}

	for _, t := range tasks {
		snap.Tasks = append(snap.Tasks, ExistingPipelineTaskInfo{
			ID:               t.ID,
			CameraID:         t.CameraID,
			AssignedNodeID:   t.AssignedNodeID.String,
			IngestInstanceID: t.IngestInstanceID,
			DesiredState:     t.DesiredState,
			ActualState:      t.ActualState,
			LeaseID:          t.LeaseID,
			LeaseExpiresAt:   t.LeaseExpiresAt,
			ConfigVersion:    t.ConfigVersion,
			ErrorMessage:     t.ErrorMessage,
		})
	}

	return snap, nil
}

func (p *PostgresStateStore) MarkNodeOffline(ctx context.Context, nodeID string) error {
	_, err := p.store.Queries().UpdateAgentNodeConfig(ctx, sqlcgen.UpdateAgentNodeConfigParams{
		NodeID: nodeID,
		Status: pgtype.Text{String: domain.NodeStatusOffline, Valid: true},
	})
	return err
}

func (p *PostgresStateStore) UpdateCameraStatus(ctx context.Context, cameraID uuid.UUID, status string) error {
	return p.store.Queries().UpdateCameraStatus(ctx, sqlcgen.UpdateCameraStatusParams{
		ID:     cameraID,
		Status: status,
	})
}

func (p *PostgresStateStore) UpsertAutoDeployment(ctx context.Context, nodeID string, operatorVersionID uuid.UUID) error {
	_, err := p.store.Queries().UpsertNodeOperatorDeployment(ctx, sqlcgen.UpsertNodeOperatorDeploymentParams{
		ID:                uuid.Must(uuid.NewV7()),
		NodeID:            nodeID,
		OperatorVersionID: operatorVersionID,
		DesiredState:      "loaded",
		ActualState:       domain.DeployStatePending,
		DeploySource:      "auto",
		ErrorMessage:      "",
	})
	return err
}

func (p *PostgresStateStore) UpdateDeploymentState(ctx context.Context, nodeID string, operatorVersionID uuid.UUID, actualState string, errMsg string) error {
	existing, err := p.store.Queries().GetNodeOperatorDeployment(ctx, sqlcgen.GetNodeOperatorDeploymentParams{
		NodeID:            nodeID,
		OperatorVersionID: operatorVersionID,
	})
	if err != nil {
		return err
	}
	return p.store.Queries().UpdateNodeOperatorActualState(ctx, sqlcgen.UpdateNodeOperatorActualStateParams{
		NodeID:            nodeID,
		OperatorVersionID: operatorVersionID,
		ActualState:       actualState,
		RefCount:          existing.RefCount,
		ActualVramMb:      existing.ActualVramMb,
		ErrorMessage:      errMsg,
	})
}

func (p *PostgresStateStore) UpdateNodeReservedVRAM(ctx context.Context, nodeID string, reservedMB int) error {
	return p.store.Queries().UpdateAgentNodeReservedVRAM(ctx, sqlcgen.UpdateAgentNodeReservedVRAMParams{
		NodeID:         nodeID,
		VramReservedMb: int32(reservedMB), // #nosec G115 -- vram MB
	})
}

func (p *PostgresStateStore) SavePipelineTaskAssignment(ctx context.Context, task ExistingPipelineTaskInfo) error {
	q := p.store.Queries()
	_, err := q.GetCameraPipelineTaskByID(ctx, task.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, createErr := q.CreateCameraPipelineTask(ctx, sqlcgen.CreateCameraPipelineTaskParams{
			ID:            task.ID,
			CameraID:      task.CameraID,
			DesiredState:  task.DesiredState,
			ActualState:   task.ActualState,
			ConfigVersion: task.ConfigVersion,
		}); createErr != nil {
			return createErr
		}
	} else if err != nil {
		return err
	}

	var assignedNode pgtype.Text
	if task.AssignedNodeID != "" {
		assignedNode = pgtype.Text{String: task.AssignedNodeID, Valid: true}
	}
	_, err = q.UpdateCameraPipelineTaskAssignment(ctx, sqlcgen.UpdateCameraPipelineTaskAssignmentParams{
		ID:               task.ID,
		AssignedNodeID:   assignedNode,
		IngestInstanceID: task.IngestInstanceID,
		LeaseID:          task.LeaseID,
		LeaseExpiresAt:   task.LeaseExpiresAt,
		ConfigVersion:    task.ConfigVersion,
		ActualState:      task.ActualState,
		ErrorMessage:     task.ErrorMessage,
	})
	return err
}

func (p *PostgresStateStore) StopPipelineTask(ctx context.Context, taskID uuid.UUID) error {
	return p.store.Queries().StopCameraPipelineTask(ctx, taskID)
}
