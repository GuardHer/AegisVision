package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/mediamtx"
	platformredis "aegisvision/backend/internal/platform/redis"
)

// Snapshot contains all state needed for one two-stage reconciliation cycle.
type Snapshot struct {
	Cameras          []CameraInfo
	ROIs             []ROIInfo
	OperatorVersions []OperatorVersionInfo
	Nodes            []NodeInfo
	Deployments      []NodeDeploymentInfo
	Pipelines        []CameraPipelineInfo
	Tasks            []ExistingPipelineTaskInfo
}

// StateStore abstracts PostgreSQL reads and writes used by aegis-scheduler.
type StateStore interface {
	LoadSnapshot(ctx context.Context) (Snapshot, error)
	MarkNodeOffline(ctx context.Context, nodeID string) error
	UpdateCameraStatus(ctx context.Context, cameraID uuid.UUID, status string) error
	UpsertAutoDeployment(ctx context.Context, nodeID string, operatorVersionID uuid.UUID) error
	UpdateDeploymentState(ctx context.Context, nodeID string, operatorVersionID uuid.UUID, actualState string, errMsg string) error
	UpdateNodeReservedVRAM(ctx context.Context, nodeID string, reservedMB int) error
	SavePipelineTaskAssignment(ctx context.Context, task ExistingPipelineTaskInfo) error
	StopPipelineTask(ctx context.Context, taskID uuid.UUID) error
}

// CommandBus routes commands to the ingest instance holding a target Agent's gRPC stream.
type CommandBus interface {
	PublishAgentCommand(ctx context.Context, ingestInstanceID string, body []byte) error
}

// MediaMTXSyncer synchronizes camera paths, queries live readiness, and builds authorized RTSP URLs.
type MediaMTXSyncer interface {
	UpsertPath(ctx context.Context, spec mediamtx.PathSpec) error
	DeletePath(ctx context.Context, streamPath string) error
	ListPathStatuses(ctx context.Context) (map[string]bool, error)
	BuildAuthorizedRTSPURL(streamPath, token string) string
}

// RedisCoordinator abstracts leader election, agent routing, and pull token storage.
type RedisCoordinator interface {
	AcquireSchedulerLeader(ctx context.Context, instanceID string, ttl time.Duration) (bool, error)
	RenewSchedulerLeader(ctx context.Context, instanceID string, ttl time.Duration) (bool, error)
	ReleaseSchedulerLeader(ctx context.Context, instanceID string) error
	GetAgentRoute(ctx context.Context, nodeID string) (string, error)
	SetStreamToken(ctx context.Context, kind, token string, payload platformredis.StreamTokenPayload, ttl time.Duration) error
}

// ArtifactURLSigner signs short-lived download URLs for operator archives.
type ArtifactURLSigner interface {
	SignOperatorArtifactURL(baseURL, operatorVersionID string, ttl time.Duration, now time.Time) string
}

// ReconcilerDeps holds explicit dependencies for Reconciler.
type ReconcilerDeps struct {
	InstanceID        string
	PublicBaseURL     string
	ArtifactSigner    ArtifactURLSigner
	State             StateStore
	Redis             RedisCoordinator
	Bus               CommandBus
	MediaMTX          MediaMTXSyncer
	Logger            *slog.Logger
	LeaderTTL         time.Duration
	LeaderRenewEvery  time.Duration
	ReconcileInterval time.Duration
	LeaseTTL          time.Duration
	NodeTimeout       time.Duration
	NowFunc           func() time.Time
}

// Reconciler runs leader-elected two-stage operator deployment and single-camera DAG pipeline reconciliation.
type Reconciler struct {
	instanceID        string
	publicBaseURL     string
	artifactSigner    ArtifactURLSigner
	state             StateStore
	redis             RedisCoordinator
	bus               CommandBus
	mediamtx          MediaMTXSyncer
	log               *slog.Logger
	leaderTTL         time.Duration
	leaderRenewEvery  time.Duration
	reconcileInterval time.Duration
	leaseTTL          time.Duration
	nodeTimeout       time.Duration
	now               func() time.Time

	isLeader  atomic.Bool
	triggerCh chan struct{}

	specMu       sync.Mutex
	lastSpecHash map[uuid.UUID]string

	camStatusMu       sync.Mutex
	lastOnlineTouchAt map[uuid.UUID]time.Time
}

// NewReconciler constructs a Reconciler with safe defaults.
func NewReconciler(deps ReconcilerDeps) *Reconciler {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.LeaderTTL <= 0 {
		deps.LeaderTTL = 10 * time.Second
	}
	if deps.LeaderRenewEvery <= 0 {
		deps.LeaderRenewEvery = 3 * time.Second
	}
	if deps.ReconcileInterval <= 0 {
		deps.ReconcileInterval = 5 * time.Second
	}
	if deps.LeaseTTL <= 0 {
		deps.LeaseTTL = 30 * time.Second
	}
	if deps.NodeTimeout <= 0 {
		deps.NodeTimeout = 15 * time.Second
	}
	if deps.NowFunc == nil {
		deps.NowFunc = func() time.Time { return time.Now().UTC() }
	}
	return &Reconciler{
		instanceID:        deps.InstanceID,
		publicBaseURL:     deps.PublicBaseURL,
		artifactSigner:    deps.ArtifactSigner,
		state:             deps.State,
		redis:             deps.Redis,
		bus:               deps.Bus,
		mediamtx:          deps.MediaMTX,
		log:               deps.Logger,
		leaderTTL:         deps.LeaderTTL,
		leaderRenewEvery:  deps.LeaderRenewEvery,
		reconcileInterval: deps.ReconcileInterval,
		leaseTTL:          deps.LeaseTTL,
		nodeTimeout:       deps.NodeTimeout,
		now:               deps.NowFunc,
		triggerCh:         make(chan struct{}, 1),
		lastSpecHash:      make(map[uuid.UUID]string),
		lastOnlineTouchAt: make(map[uuid.UUID]time.Time),
	}
}

// IsLeader reports whether this instance holds the scheduler leader lock.
func (r *Reconciler) IsLeader() bool { return r.isLeader.Load() }

// TriggerReconcile requests an out-of-band reconciliation cycle.
func (r *Reconciler) TriggerReconcile() {
	select {
	case r.triggerCh <- struct{}{}:
	default:
	}
}

// Run executes leader election and reconciliation/lease loops until ctx ends.
func (r *Reconciler) Run(ctx context.Context) error {
	defer func() {
		if r.isLeader.Swap(false) {
			relCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = r.redis.ReleaseSchedulerLeader(relCtx, r.instanceID)
		}
	}()

	leaseRenewInterval := r.leaseTTL / 3
	if leaseRenewInterval < 200*time.Millisecond {
		leaseRenewInterval = 200 * time.Millisecond
	}

	leaderTick := time.NewTicker(r.leaderRenewEvery)
	defer leaderTick.Stop()
	reconcileTick := time.NewTicker(r.reconcileInterval)
	defer reconcileTick.Stop()
	leaseTick := time.NewTicker(leaseRenewInterval)
	defer leaseTick.Stop()

	r.tryAcquireOrRenewLeader(ctx)
	if r.IsLeader() {
		if err := r.ReconcileOnce(ctx); err != nil {
			r.log.Warn("initial reconcile failed", "err", err)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-leaderTick.C:
			wasLeader := r.IsLeader()
			r.tryAcquireOrRenewLeader(ctx)
			if !wasLeader && r.IsLeader() {
				if err := r.ReconcileOnce(ctx); err != nil {
					r.log.Warn("post-election reconcile failed", "err", err)
				}
			}
		case <-reconcileTick.C:
			if r.IsLeader() {
				if err := r.ReconcileOnce(ctx); err != nil {
					r.log.Warn("scheduled reconcile failed", "err", err)
				}
			}
		case <-r.triggerCh:
			if r.IsLeader() {
				if err := r.ReconcileOnce(ctx); err != nil {
					r.log.Warn("triggered reconcile failed", "err", err)
				}
			}
		case <-leaseTick.C:
			if r.IsLeader() {
				if err := r.RenewLeasesOnce(ctx); err != nil {
					r.log.Warn("lease renewal pass failed", "err", err)
				}
			}
		}
	}
}

func (r *Reconciler) tryAcquireOrRenewLeader(ctx context.Context) {
	if r.IsLeader() {
		ok, err := r.redis.RenewSchedulerLeader(ctx, r.instanceID, r.leaderTTL)
		if err != nil || !ok {
			r.isLeader.Store(false)
		}
		return
	}
	ok, err := r.redis.AcquireSchedulerLeader(ctx, r.instanceID, r.leaderTTL)
	if err == nil && ok {
		r.isLeader.Store(true)
	}
}

// ReconcileOnce runs a single two-stage reconciliation pass.
func (r *Reconciler) ReconcileOnce(ctx context.Context) error {
	snap, err := r.state.LoadSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("load snapshot: %w", err)
	}
	now := r.now()

	// 1. Mark stale online nodes offline.
	for i := range snap.Nodes {
		n := &snap.Nodes[i]
		if n.Status == domain.NodeStatusOnline && !IsNodeHealthy(*n, now, r.nodeTimeout) {
			if markErr := r.state.MarkNodeOffline(ctx, n.NodeID); markErr != nil {
				r.log.Warn("mark node offline failed", "node_id", n.NodeID, "err", markErr)
			} else {
				n.Status = domain.NodeStatusOffline
			}
		}
	}

	// 2. Sync camera paths & statuses with MediaMTX.
	r.syncMediaMTX(ctx, snap.Cameras)

	// 3. Build planner input maps.
	cams := make(map[uuid.UUID]CameraInfo, len(snap.Cameras))
	for _, c := range snap.Cameras {
		cams[c.ID] = c
	}
	roisByCam := make(map[uuid.UUID][]ROIInfo)
	for _, roi := range snap.ROIs {
		roisByCam[roi.CameraID] = append(roisByCam[roi.CameraID], roi)
	}
	opVers := make(map[uuid.UUID]OperatorVersionInfo, len(snap.OperatorVersions))
	for _, v := range snap.OperatorVersions {
		opVers[v.ID] = v
	}

	plan := PlanDeploymentsAndPipelines(TwoStagePlanInput{
		Now:              now,
		NodeTimeout:      r.nodeTimeout,
		Cameras:          cams,
		OperatorVersions: opVers,
		Nodes:            snap.Nodes,
		Deployments:      snap.Deployments,
		Pipelines:        snap.Pipelines,
		ExistingTasks:    snap.Tasks,
	})

	// 4. Persist node VRAM reservations & auto-deploy requests.
	for nid, reserved := range plan.ReservedVRAMByNode {
		_ = r.state.UpdateNodeReservedVRAM(ctx, nid, reserved)
	}
	for _, autoReq := range plan.AutoDeployRequests {
		if err := r.state.UpsertAutoDeployment(ctx, autoReq.NodeID, autoReq.OperatorVersionID); err != nil {
			r.log.Warn("upsert auto deployment failed", "node_id", autoReq.NodeID, "err", err)
		}
	}

	// 5. Dispatch Stage-1 operator deploy/unload commands.
	for _, act := range plan.DeployActions {
		op, ok := opVers[act.OperatorVersionID]
		if !ok {
			continue
		}
		ingestID, routeErr := r.redis.GetAgentRoute(ctx, act.NodeID)
		if routeErr != nil || ingestID == "" {
			continue
		}
		downloadURL := ""
		if r.artifactSigner != nil && r.publicBaseURL != "" {
			downloadURL = r.artifactSigner.SignOperatorArtifactURL(r.publicBaseURL, op.ID.String(), 10*time.Minute, now)
		}
		_ = r.state.UpdateDeploymentState(ctx, act.NodeID, op.ID, domain.DeployStateDownloading, "")
		if err := r.publishCommand(ctx, ingestID, AgentCommandEnvelope{
			NodeID:      act.NodeID,
			CommandType: CmdDeployOperator,
			DeployOperator: &DeployOperatorPayload{
				OperatorVersionID: op.ID.String(),
				OperatorKey:       op.OperatorKey,
				Version:           op.Version,
				DownloadURL:       downloadURL,
				SHA256:            op.ArtifactSHA256,
				EstimatedVRAMMB:   int32(act.EstimatedVRAMMB), // #nosec G115 -- vram MB
			},
		}); err != nil {
			r.log.Warn("publish deploy_operator failed", "node_id", act.NodeID, "err", err)
		}
	}

	for _, act := range plan.UnloadActions {
		ingestID, routeErr := r.redis.GetAgentRoute(ctx, act.NodeID)
		if routeErr != nil || ingestID == "" {
			continue
		}
		_ = r.state.UpdateDeploymentState(ctx, act.NodeID, act.OperatorVersionID, domain.DeployStateUnloading, "")
		_ = r.publishCommand(ctx, ingestID, AgentCommandEnvelope{
			NodeID:      act.NodeID,
			CommandType: CmdUnloadOperator,
			UnloadOperator: &UnloadOperatorPayload{
				OperatorVersionID: act.OperatorVersionID.String(),
			},
		})
	}

	// 6. Reconcile Stage-2 single-camera DAG pipeline tasks.
	existingByCam := make(map[uuid.UUID]ExistingPipelineTaskInfo, len(snap.Tasks))
	for _, t := range snap.Tasks {
		if t.DesiredState == domain.PipelineStateRunning {
			existingByCam[t.CameraID] = t
		}
	}

	desiredCamSet := make(map[uuid.UUID]struct{}, len(plan.Pipelines))
	for _, pp := range plan.Pipelines {
		desiredCamSet[pp.CameraID] = struct{}{}
		existing, hasExisting := existingByCam[pp.CameraID]

		if pp.AssignedNodeID == "" {
			taskID := uuid.Must(uuid.NewV7())
			if hasExisting {
				taskID = existing.ID
			}
			_ = r.state.SavePipelineTaskAssignment(ctx, ExistingPipelineTaskInfo{
				ID:            taskID,
				CameraID:      pp.CameraID,
				DesiredState:  domain.PipelineStateRunning,
				ActualState:   domain.PipelineStatePending,
				ConfigVersion: pp.ConfigVersion,
				ErrorMessage:  pp.UnassignedReason,
			})
			continue
		}

		if pp.TargetState == domain.PipelineStateWaitingOperators {
			taskID := uuid.Must(uuid.NewV7())
			if hasExisting {
				taskID = existing.ID
			}
			_ = r.state.SavePipelineTaskAssignment(ctx, ExistingPipelineTaskInfo{
				ID:             taskID,
				CameraID:       pp.CameraID,
				AssignedNodeID: pp.AssignedNodeID,
				DesiredState:   domain.PipelineStateRunning,
				ActualState:    domain.PipelineStateWaitingOperators,
				ConfigVersion:  pp.ConfigVersion,
				ErrorMessage:   "waiting for node operators to finish loading",
			})
			continue
		}

		ingestID, routeErr := r.redis.GetAgentRoute(ctx, pp.AssignedNodeID)
		if routeErr != nil || ingestID == "" {
			continue
		}

		specHash := hashPipelineSpec(pp.DAGSpec, roisByCam[pp.CameraID], pp.ConfigVersion)

		// Case A: Already running on same node -> send UpsertPipeline only if spec/config_version changed (zero-downtime hot-swap).
		if hasExisting && existing.AssignedNodeID == pp.AssignedNodeID && existing.ActualState == domain.PipelineStateRunning {
			r.specMu.Lock()
			prevHash := r.lastSpecHash[existing.ID]
			r.specMu.Unlock()
			if prevHash == specHash && existing.ConfigVersion == pp.ConfigVersion {
				continue
			}
			streamURL, err := r.issuePullStreamURL(ctx, existing.ID, pp.StreamPath)
			if err != nil {
				continue
			}
			leaseID := existing.LeaseID.UUID
			if !existing.LeaseID.Valid {
				leaseID = uuid.Must(uuid.NewV7())
			}
			exp := now.Add(r.leaseTTL)
			if err := r.publishCommand(ctx, ingestID, AgentCommandEnvelope{
				NodeID:      pp.AssignedNodeID,
				CommandType: CmdUpsertPipeline,
				UpsertPipeline: &UpsertPipelinePayload{
					TaskID:          existing.ID.String(),
					CameraID:        pp.CameraID.String(),
					StreamURL:       streamURL,
					StreamProtocol:  "rtsp",
					ROIs:            buildCommandROIs(roisByCam[pp.CameraID]),
					DAGSpec:         pp.DAGSpec,
					LeaseID:         leaseID.String(),
					LeaseTTLSeconds: int32(r.leaseTTL.Seconds()), // #nosec G115 -- lease TTL seconds
					ConfigVersion:   pp.ConfigVersion,
				},
			}); err != nil {
				continue
			}
			_ = r.state.SavePipelineTaskAssignment(ctx, ExistingPipelineTaskInfo{
				ID:               existing.ID,
				CameraID:         pp.CameraID,
				AssignedNodeID:   pp.AssignedNodeID,
				IngestInstanceID: ingestID,
				DesiredState:     domain.PipelineStateRunning,
				ActualState:      domain.PipelineStateRunning,
				LeaseID:          uuid.NullUUID{UUID: leaseID, Valid: true},
				LeaseExpiresAt:   &exp,
				ConfigVersion:    pp.ConfigVersion,
			})
			r.specMu.Lock()
			r.lastSpecHash[existing.ID] = specHash
			r.specMu.Unlock()
			continue
		}

		// Case B: New placement or node migration -> remove from old node if needed, then UpsertPipeline on target node.
		if hasExisting && existing.AssignedNodeID != "" && existing.AssignedNodeID != pp.AssignedNodeID && existing.IngestInstanceID != "" {
			_ = r.publishCommand(ctx, existing.IngestInstanceID, AgentCommandEnvelope{
				NodeID:      existing.AssignedNodeID,
				CommandType: CmdRemovePipeline,
				RemovePipeline: &RemovePipelinePayload{
					TaskID:   existing.ID.String(),
					CameraID: existing.CameraID.String(),
					Reason:   "rescheduled",
				},
			})
		}

		taskID := uuid.Must(uuid.NewV7())
		if hasExisting {
			taskID = existing.ID
		}
		leaseID := uuid.Must(uuid.NewV7())
		exp := now.Add(r.leaseTTL)
		streamURL, err := r.issuePullStreamURL(ctx, taskID, pp.StreamPath)
		if err != nil {
			continue
		}

		if err := r.publishCommand(ctx, ingestID, AgentCommandEnvelope{
			NodeID:      pp.AssignedNodeID,
			CommandType: CmdUpsertPipeline,
			UpsertPipeline: &UpsertPipelinePayload{
				TaskID:          taskID.String(),
				CameraID:        pp.CameraID.String(),
				StreamURL:       streamURL,
				StreamProtocol:  "rtsp",
				ROIs:            buildCommandROIs(roisByCam[pp.CameraID]),
				DAGSpec:         pp.DAGSpec,
				LeaseID:         leaseID.String(),
				LeaseTTLSeconds: int32(r.leaseTTL.Seconds()), // #nosec G115 -- lease TTL seconds
				ConfigVersion:   pp.ConfigVersion,
			},
		}); err != nil {
			continue
		}

		_ = r.state.SavePipelineTaskAssignment(ctx, ExistingPipelineTaskInfo{
			ID:               taskID,
			CameraID:         pp.CameraID,
			AssignedNodeID:   pp.AssignedNodeID,
			IngestInstanceID: ingestID,
			DesiredState:     domain.PipelineStateRunning,
			ActualState:      domain.PipelineStateRunning,
			LeaseID:          uuid.NullUUID{UUID: leaseID, Valid: true},
			LeaseExpiresAt:   &exp,
			ConfigVersion:    pp.ConfigVersion,
		})
		r.specMu.Lock()
		r.lastSpecHash[taskID] = specHash
		r.specMu.Unlock()
	}

	// 7. Stop obsolete camera pipeline tasks whose camera/pipeline was disabled or deleted.
	for camID, t := range existingByCam {
		if _, wanted := desiredCamSet[camID]; wanted {
			continue
		}
		if t.AssignedNodeID != "" && t.IngestInstanceID != "" {
			_ = r.publishCommand(ctx, t.IngestInstanceID, AgentCommandEnvelope{
				NodeID:      t.AssignedNodeID,
				CommandType: CmdRemovePipeline,
				RemovePipeline: &RemovePipelinePayload{
					TaskID:   t.ID.String(),
					CameraID: t.CameraID.String(),
					Reason:   "pipeline_disabled",
				},
			})
		}
		_ = r.state.StopPipelineTask(ctx, t.ID)
		r.specMu.Lock()
		delete(r.lastSpecHash, t.ID)
		r.specMu.Unlock()
	}

	return nil
}

// RenewLeasesOnce extends active camera pipeline leases and refreshes short-lived RTSP tokens.
func (r *Reconciler) RenewLeasesOnce(ctx context.Context) error {
	snap, err := r.state.LoadSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("load snapshot for lease renew: %w", err)
	}
	now := r.now()
	cams := make(map[uuid.UUID]CameraInfo, len(snap.Cameras))
	for _, c := range snap.Cameras {
		cams[c.ID] = c
	}

	for _, t := range snap.Tasks {
		if t.DesiredState != domain.PipelineStateRunning || t.ActualState != domain.PipelineStateRunning || t.AssignedNodeID == "" {
			continue
		}
		cam, ok := cams[t.CameraID]
		if !ok || !cam.Enabled {
			continue
		}
		ingestID, err := r.redis.GetAgentRoute(ctx, t.AssignedNodeID)
		if err != nil || ingestID == "" {
			continue
		}
		streamURL, err := r.issuePullStreamURL(ctx, t.ID, cam.StreamPath)
		if err != nil {
			continue
		}
		leaseID := t.LeaseID.UUID
		if !t.LeaseID.Valid {
			leaseID = uuid.Must(uuid.NewV7())
		}
		exp := now.Add(r.leaseTTL)
		if err := r.publishCommand(ctx, ingestID, AgentCommandEnvelope{
			NodeID:      t.AssignedNodeID,
			CommandType: CmdRenewLease,
			RenewLease: &RenewLeasePayload{
				TaskID:             t.ID.String(),
				CameraID:           t.CameraID.String(),
				LeaseID:            leaseID.String(),
				LeaseTTLSeconds:    int32(r.leaseTTL.Seconds()), // #nosec G115 -- lease TTL seconds
				RefreshedStreamURL: streamURL,
			},
		}); err != nil {
			continue
		}
		t.LeaseID = uuid.NullUUID{UUID: leaseID, Valid: true}
		t.LeaseExpiresAt = &exp
		t.IngestInstanceID = ingestID
		_ = r.state.SavePipelineTaskAssignment(ctx, t)
	}
	return nil
}

func (r *Reconciler) syncMediaMTX(ctx context.Context, cameras []CameraInfo) {
	if r.mediamtx == nil {
		return
	}
	for _, c := range cameras {
		if c.Enabled && c.StreamPath != "" && c.SourceURL != "" {
			_ = r.mediamtx.UpsertPath(ctx, mediamtx.PathSpec{
				StreamPath: c.StreamPath,
				SourceURL:  c.SourceURL,
			})
			if c.SubStreamURL != "" {
				_ = r.mediamtx.UpsertPath(ctx, mediamtx.PathSpec{
					StreamPath: c.StreamPath + "_sub",
					SourceURL:  c.SubStreamURL,
				})
			}
		}
	}
	statuses, err := r.mediamtx.ListPathStatuses(ctx)
	if err != nil {
		return
	}
	now := r.now()
	for _, c := range cameras {
		if !c.Enabled {
			continue
		}
		nextStatus := "offline"
		if statuses[c.StreamPath] {
			nextStatus = "online"
		}
		if nextStatus != c.Status {
			_ = r.state.UpdateCameraStatus(ctx, c.ID, nextStatus)
		} else if nextStatus == "online" {
			r.camStatusMu.Lock()
			last := r.lastOnlineTouchAt[c.ID]
			shouldTouch := now.Sub(last) >= time.Minute
			if shouldTouch {
				r.lastOnlineTouchAt[c.ID] = now
			}
			r.camStatusMu.Unlock()
			if shouldTouch {
				_ = r.state.UpdateCameraStatus(ctx, c.ID, "online")
			}
		}
	}
}

func hashPipelineSpec(dagSpec []byte, rois []ROIInfo, cfgVer int64) string {
	h := sha256.New()
	_, _ = h.Write(dagSpec)
	rawROIs, _ := json.Marshal(rois)
	_, _ = h.Write(rawROIs)
	_, _ = fmt.Fprintf(h, ":%d", cfgVer)
	return hex.EncodeToString(h.Sum(nil))
}

var _ = errors.Is
