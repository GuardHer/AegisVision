package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
	"aegisvision/backend/internal/rules"
)

// PostgresRepo adapts postgres.Store to ingest.Repository and provides rule hot-reloading.
type PostgresRepo struct {
	store *postgres.Store
}

// NewPostgresRepo constructs a PostgreSQL-backed Repository for aegis-ingest.
func NewPostgresRepo(store *postgres.Store) *PostgresRepo {
	return &PostgresRepo{store: store}
}

// UpsertAgentNode registers or refreshes an online compute host with hardware profile.
func (r *PostgresRepo) UpsertAgentNode(ctx context.Context, node NodeRegistration) error {
	meta := node.Meta
	if len(meta) == 0 {
		meta = []byte(`{}`)
	}
	maxStreams := int32(node.MaxVideoStreams) // #nosec G115 -- stream cap
	if maxStreams <= 0 {
		maxStreams = 8
	}
	arch := node.Arch
	if arch == "" {
		arch = "amd64"
	}
	accel := node.Accelerator
	if accel == "" {
		accel = "cpu"
	}
	rtAPI := node.RuntimeAPIVersion
	if rtAPI == "" {
		rtAPI = "1.0"
	}
	rtStatus := node.RuntimeStatus
	if rtStatus == "" {
		rtStatus = "ready"
	}
	_, err := r.store.Queries().UpsertAgentNode(ctx, sqlcgen.UpsertAgentNodeParams{
		NodeID:            node.NodeID,
		Hostname:          node.Hostname,
		IpAddr:            node.IPAddr,
		Status:            domain.NodeStatusOnline,
		Meta:              meta,
		Arch:              arch,
		Accelerator:       accel,
		GpuModel:          node.GPUModel,
		CudaVersion:       node.CUDAVersion,
		RuntimeApiVersion: rtAPI,
		RuntimeStatus:     rtStatus,
		VramTotalMb:       int32(node.VRAMTotalMB), // #nosec G115 -- vram MB
		VramFreeMb:        int32(node.VRAMFreeMB),  // #nosec G115 -- vram MB
		MaxVideoStreams:   maxStreams,
		RunningStreams:    0,
	})
	return err
}

// UpdateAgentHeartbeat records node heartbeat load, VRAM, and runtime status.
func (r *PostgresRepo) UpdateAgentHeartbeat(ctx context.Context, hb NodeHeartbeatUpdate) error {
	meta := hb.Meta
	if len(meta) == 0 {
		meta = []byte(`{}`)
	}
	rtStatus := hb.RuntimeStatus
	if rtStatus == "" {
		rtStatus = "ready"
	}
	return r.store.Queries().UpdateAgentNodeHeartbeat(ctx, sqlcgen.UpdateAgentNodeHeartbeatParams{
		NodeID:         hb.NodeID,
		RunningStreams: int32(hb.RunningStreams), // #nosec G115 -- stream count
		VramTotalMb:    int32(hb.VRAMTotalMB),    // #nosec G115 -- vram MB
		VramFreeMb:     int32(hb.VRAMFreeMB),     // #nosec G115 -- vram MB
		RuntimeStatus:  rtStatus,
		Meta:           meta,
	})
}

// UpdateNodeOperatorState updates node_operator_deployments actual state, ref_count, and actual_vram_mb.
func (r *PostgresRepo) UpdateNodeOperatorState(ctx context.Context, nodeID, operatorVersionID, actualState string, refCount, actualVRAMMB int, errMsg string) error {
	verID, err := uuid.Parse(operatorVersionID)
	if err != nil || nodeID == "" {
		return nil
	}
	return r.store.Queries().UpdateNodeOperatorActualState(ctx, sqlcgen.UpdateNodeOperatorActualStateParams{
		NodeID:            nodeID,
		OperatorVersionID: verID,
		ActualState:       actualState,
		RefCount:          int32(refCount),     // #nosec G115 -- ref count
		ActualVramMb:      int32(actualVRAMMB), // #nosec G115 -- vram MB
		ErrorMessage:      errMsg,
	})
}

// ReconcileNodeOperators reconciles node_operator_deployments against the live set of loaded operators
// reported by a healthy runtime:
// 1. Operators with desired_state='unloaded' that are no longer loaded transition to actual_state='unloaded'.
// 2. Operators with desired_state='loaded' & actual_state='loaded' that vanished (e.g. runtime restart)
//    transition back to actual_state='pending' so the scheduler re-deploys them.
func (r *PostgresRepo) ReconcileNodeOperators(ctx context.Context, nodeID string, loadedVersionIDs []string) error {
	if nodeID == "" {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(loadedVersionIDs))
	for _, raw := range loadedVersionIDs {
		if id, err := uuid.Parse(raw); err == nil {
			ids = append(ids, id)
		}
	}
	if err := r.store.Queries().ReconcileMissingUnloadedOperators(ctx, sqlcgen.ReconcileMissingUnloadedOperatorsParams{
		NodeID:  nodeID,
		Column2: ids,
	}); err != nil {
		return err
	}
	return r.store.Queries().ReconcileMissingLoadedOperators(ctx, sqlcgen.ReconcileMissingLoadedOperatorsParams{
		NodeID:  nodeID,
		Column2: ids,
	})
}

// UpdateTaskState updates camera_pipeline_tasks.actual_state and error_message.
func (r *PostgresRepo) UpdateTaskState(ctx context.Context, taskID, actualState, errMsg string) error {
	id, err := uuid.Parse(taskID)
	if err != nil {
		return nil
	}
	return r.store.Queries().UpdateCameraPipelineTaskState(ctx, sqlcgen.UpdateCameraPipelineTaskStateParams{
		ID:           id,
		ActualState:  actualState,
		ErrorMessage: errMsg,
	})
}

// UpdateTaskLastFrame updates camera_pipeline_tasks.last_frame_at.
func (r *PostgresRepo) UpdateTaskLastFrame(ctx context.Context, taskID string, ts time.Time) error {
	id, err := uuid.Parse(taskID)
	if err != nil {
		return nil
	}
	return r.store.Queries().UpdateCameraPipelineTaskLastFrame(ctx, sqlcgen.UpdateCameraPipelineTaskLastFrameParams{
		ID:          id,
		LastFrameAt: &ts,
	})
}

// CreateAlarmIdempotent inserts an alarm and its initial alarm_deliveries inside a single transaction,
// returning created=false cleanly if event_dedup_key already exists.
func (r *PostgresRepo) CreateAlarmIdempotent(ctx context.Context, alarm PersistedAlarm) (bool, []AlarmChannelBinding, error) {
	var dedup pgtype.Text
	if alarm.EventDedupKey != "" {
		dedup = pgtype.Text{String: alarm.EventDedupKey, Valid: true}
		if _, err := r.store.Queries().GetAlarmByDedupKey(ctx, dedup); err == nil {
			return false, nil, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return false, nil, err
		}
	}

	var bindings []AlarmChannelBinding
	err := r.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		var zoneID uuid.NullUUID
		cam, camErr := q.GetCameraByID(ctx, alarm.CameraID)
		if camErr == nil {
			zoneID = cam.ZoneID
		} else if !errors.Is(camErr, pgx.ErrNoRows) {
			return camErr
		}
		if _, err := q.CreateAlarm(ctx, sqlcgen.CreateAlarmParams{
			ID:                 alarm.ID,
			EventDedupKey:      dedup,
			CameraID:           uuid.NullUUID{UUID: alarm.CameraID, Valid: alarm.CameraID != uuid.Nil},
			ZoneID:             zoneID,
			RoiID:              alarm.ROIID,
			RuleID:             alarm.RuleID,
			OperatorVersionID:  alarm.OperatorVersionID,
			PipelineNodeID:     alarm.PipelineNodeID,
			RuleMode:           alarm.RuleMode,
			Title:              alarm.Title,
			Severity:           alarm.Severity,
			TriggeredAt:        alarm.TriggeredAt,
			DetectedCount:      int32(alarm.DetectedCount), // #nosec G115 -- detection count
			DetectionsSnapshot: alarm.DetectionsSnapshot,
			RoiSnapshot:        alarm.ROISnapshot,
			ImageObjectKey:     alarm.ImageObjectKey,
			VideoObjectKey:     "",
			VideoStatus:        alarm.VideoStatus,
			SopTrace:           alarm.SOPTrace,
		}); err != nil {
			return err
		}

		if alarm.RuleMode == domain.RuleModeSOPSequence && alarm.RuleID.Valid {
			startedAt := alarm.SOPStartedAt
			if startedAt.IsZero() {
				startedAt = alarm.TriggeredAt
			}
			durMs := alarm.SOPDurationMs
			if durMs < 0 {
				durMs = 0
			}
			if _, sopErr := q.CreateSOPCycle(ctx, sqlcgen.CreateSOPCycleParams{
				ID:                uuid.Must(uuid.NewV7()),
				RuleID:            alarm.RuleID,
				CameraID:          alarm.CameraID,
				ZoneID:            zoneID,
				OperatorVersionID: alarm.OperatorVersionID,
				Outcome:           domain.SOPOutcomeViolated,
				ViolationType:     alarm.ViolationType,
				AlarmID:           uuid.NullUUID{UUID: alarm.ID, Valid: true},
				StartedAt:         startedAt,
				EndedAt:           alarm.TriggeredAt,
				DurationMs:        int32(min(durMs, 2147483647)), // #nosec G115 -- bounded int32 ms
			}); sopErr != nil {
				return sopErr
			}
		}

		channelMap := make(map[uuid.UUID]sqlcgen.AlarmChannel)
		var orderedChannels []sqlcgen.AlarmChannel
		addChannel := func(ch sqlcgen.AlarmChannel) {
			if _, exists := channelMap[ch.ID]; !exists {
				channelMap[ch.ID] = ch
				orderedChannels = append(orderedChannels, ch)
			}
		}

		if alarm.RuleID.Valid {
			channels, chErr := q.ListChannelsByRule(ctx, alarm.RuleID.UUID)
			if chErr != nil {
				return chErr
			}
			for _, ch := range channels {
				addChannel(ch)
			}
		}

		// Merge channels with explicit routing_rules.auto_route == true (recursive zone tree + severity + rule_mode).
		enabledChs, allChErr := q.ListEnabledAlarmChannels(ctx)
		if allChErr != nil {
			return allChErr
		}
		var zoneAncestors map[uuid.UUID]struct{}
		if zoneID.Valid {
			if allZones, zErr := q.ListZones(ctx); zErr == nil {
				zoneAncestors = buildZoneAncestorSet(allZones, zoneID.UUID)
			}
		}
		for _, ch := range enabledChs {
			if matchesChannelAutoRoute(ch.RoutingRules, alarm.Severity, alarm.RuleMode, zoneID, zoneAncestors) {
				addChannel(ch)
			}
		}

		for _, ch := range orderedChannels {
			if _, dErr := q.CreateAlarmDelivery(ctx, sqlcgen.CreateAlarmDeliveryParams{
				ID:          uuid.Must(uuid.NewV7()),
				AlarmID:     alarm.ID,
				ChannelID:   ch.ID,
				ChannelType: ch.ChannelType,
				Status:      "pending",
				MaxAttempts: 4,
			}); dErr != nil {
				return dErr
			}
			bindings = append(bindings, AlarmChannelBinding{
				ChannelID:   ch.ID,
				ChannelType: ch.ChannelType,
			})
		}
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && alarm.EventDedupKey != "" {
			return false, nil, nil
		}
		return false, nil, err
	}
	return true, bindings, nil
}

// RecordCompliantSOPCycle inserts a compliant sop_cycles row for accurate SOP compliance analytics.
func (r *PostgresRepo) RecordCompliantSOPCycle(ctx context.Context, cycle PersistedSOPCycle) error {
	q := r.store.Queries()
	var zoneID uuid.NullUUID
	if cam, err := q.GetCameraByID(ctx, cycle.CameraID); err == nil {
		zoneID = cam.ZoneID
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	durMs := cycle.DurationMs
	if durMs < 0 {
		durMs = 0
	}
	_, err := q.CreateSOPCycle(ctx, sqlcgen.CreateSOPCycleParams{
		ID:                uuid.Must(uuid.NewV7()),
		RuleID:            uuid.NullUUID{UUID: cycle.RuleID, Valid: true},
		CameraID:          cycle.CameraID,
		ZoneID:            zoneID,
		OperatorVersionID: cycle.OperatorVersionID,
		Outcome:           domain.SOPOutcomeCompliant,
		ViolationType:     "",
		AlarmID:           uuid.NullUUID{},
		StartedAt:         cycle.StartedAt,
		EndedAt:           cycle.EndedAt,
		DurationMs:        int32(min(durMs, 2147483647)), // #nosec G115 -- bounded int32 ms
	})
	return err
}

// GetCameraName resolves a camera's display name for realtime WS alert formatting.
func (r *PostgresRepo) GetCameraName(ctx context.Context, cameraID uuid.UUID) string {
	cam, err := r.store.Queries().GetCameraByID(ctx, cameraID)
	if err != nil {
		return cameraID.String()
	}
	return cam.Name
}

// GetCameraZoneID resolves a camera's assigned spatial zone ID for realtime WS RBAC filtering.
func (r *PostgresRepo) GetCameraZoneID(ctx context.Context, cameraID uuid.UUID) uuid.NullUUID {
	cam, err := r.store.Queries().GetCameraByID(ctx, cameraID)
	if err != nil {
		return uuid.NullUUID{}
	}
	return cam.ZoneID
}

// ReloadRules loads all enabled cameras, ROIs, arming schedules, and rules from PostgreSQL into the in-memory rules.Engine.
func (r *PostgresRepo) ReloadRules(ctx context.Context, eng *rules.Engine) error {
	q := r.store.Queries()
	cams, err := q.ListCameras(ctx)
	if err != nil {
		return fmt.Errorf("list cameras for rule reload: %w", err)
	}
	dbRules, err := q.ListEnabledRules(ctx)
	if err != nil {
		return fmt.Errorf("list enabled rules for reload: %w", err)
	}
	dbSchedules, err := q.ListArmingSchedules(ctx)
	if err != nil {
		return fmt.Errorf("list arming schedules for reload: %w", err)
	}
	schedByID := make(map[uuid.UUID]*rules.ArmingSchedule, len(dbSchedules))
	for _, s := range dbSchedules {
		parsed, pErr := rules.ParseArmingSchedule(s.ID.String(), s.Name, s.Timezone, s.Enabled, s.WeeklyWindows, s.ExcludeDates, s.IncludeDates)
		if pErr != nil {
			// Fail closed (disarmed) instead of failing open to 24x7 if a schedule template is corrupt.
			schedByID[s.ID] = &rules.ArmingSchedule{ID: s.ID.String(), Name: s.Name, Enabled: false}
			continue
		}
		schedByID[s.ID] = parsed
	}

	roiByID := make(map[uuid.UUID]rules.ROI)
	roisByCamera := make(map[uuid.UUID]map[string]rules.ROI, len(cams))
	for _, cam := range cams {
		rois, roiErr := q.ListCameraROIsByCamera(ctx, cam.ID)
		if roiErr != nil {
			return fmt.Errorf("list rois for camera %s: %w", cam.ID, roiErr)
		}
		camMap := make(map[string]rules.ROI, len(rois))
		for _, roi := range rois {
			if !roi.Enabled {
				continue
			}
			var pts []rules.Point
			_ = json.Unmarshal(roi.Points, &pts)
			parsedROI := rules.ROI{
				ID:      roi.ID.String(),
				Name:    roi.Name,
				ROIType: roi.RoiType,
				Points:  pts,
			}
			roiByID[roi.ID] = parsedROI
			camMap[parsedROI.ID] = parsedROI
		}
		roisByCamera[cam.ID] = camMap
	}

	grouped := make(map[string][]rules.Rule)
	for _, cam := range cams {
		grouped[cam.ID.String()] = nil
	}

	for _, dr := range dbRules {
		roi, ok := roiByID[dr.RoiID]
		if !ok {
			continue
		}
		var params rules.RuleParams
		_ = json.Unmarshal(dr.Params, &params)
		var sched *rules.ArmingSchedule
		if dr.ScheduleID.Valid {
			sched = schedByID[dr.ScheduleID.UUID]
		}
		opVerStr := ""
		if dr.OperatorVersionID.Valid {
			opVerStr = dr.OperatorVersionID.UUID.String()
		}
		grouped[dr.CameraID.String()] = append(grouped[dr.CameraID.String()], rules.Rule{
			ID:                 dr.ID.String(),
			CameraID:           dr.CameraID.String(),
			ROI:                roi,
			CameraROIs:         roisByCamera[dr.CameraID],
			AlgorithmVersionID: opVerStr,
			OperatorVersionID:  opVerStr,
			PipelineNodeID:     dr.PipelineNodeID,
			Name:               dr.Name,
			RuleMode:           dr.RuleMode,
			Params:             params,
			Schedule:           sched,
			RecordVideo:        dr.RecordVideo,
			VideoPreSeconds:    int(dr.VideoPreSeconds),
			VideoPostSeconds:   int(dr.VideoPostSeconds),
			Enabled:            dr.Enabled,
		})
	}

	for camID, list := range grouped {
		eng.SetCameraRules(camID, list)
	}
	return nil
}

type channelRoutingRules struct {
	AutoRoute  bool     `json:"auto_route"`
	Severities []string `json:"severities"`
	ZoneIDs    []string `json:"zone_ids"`
	RuleModes  []string `json:"rule_modes"`
}

func buildZoneAncestorSet(zones []sqlcgen.Zone, leafID uuid.UUID) map[uuid.UUID]struct{} {
	parentByID := make(map[uuid.UUID]uuid.NullUUID, len(zones))
	for _, z := range zones {
		parentByID[z.ID] = z.ParentID
	}
	anc := map[uuid.UUID]struct{}{leafID: {}}
	cur := leafID
	for len(anc) <= len(zones)+1 {
		p, ok := parentByID[cur]
		if !ok || !p.Valid {
			break
		}
		if _, seen := anc[p.UUID]; seen {
			break
		}
		anc[p.UUID] = struct{}{}
		cur = p.UUID
	}
	return anc
}

func matchesChannelAutoRoute(raw json.RawMessage, severity, ruleMode string, zoneID uuid.NullUUID, zoneAncestors map[uuid.UUID]struct{}) bool {
	if len(raw) == 0 {
		return false
	}
	var rr channelRoutingRules
	if err := json.Unmarshal(raw, &rr); err != nil || !rr.AutoRoute {
		return false
	}
	if len(rr.Severities) > 0 && !containsString(rr.Severities, severity) {
		return false
	}
	if len(rr.RuleModes) > 0 && !containsString(rr.RuleModes, ruleMode) {
		return false
	}
	if len(rr.ZoneIDs) > 0 {
		if !zoneID.Valid {
			return false
		}
		matchedZone := false
		for _, rawZ := range rr.ZoneIDs {
			zid, err := uuid.Parse(rawZ)
			if err == nil {
				if _, ok := zoneAncestors[zid]; ok {
					matchedZone = true
					break
				}
			}
		}
		if !matchedZone {
			return false
		}
	}
	return true
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
