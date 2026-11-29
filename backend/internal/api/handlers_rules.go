package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/dagcompiler"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

// RulesHandler manages per-camera business rules (ROI + behavior template or DAG node binding)
// and automatically recompiles the camera's standard-mode shared DAG pipeline on rule changes.
type RulesHandler struct {
	store *postgres.Store
	pub   EventPublisher
	log   *slog.Logger
}

// NewRulesHandler constructs a RulesHandler.
func NewRulesHandler(store *postgres.Store, pub EventPublisher, log *slog.Logger) *RulesHandler {
	return &RulesHandler{store: store, pub: pub, log: log}
}

type createRuleRequest struct {
	ROIID              string          `json:"roi_id" binding:"required"`
	BehaviorTemplateID string          `json:"behavior_template_id"`
	PipelineNodeID     string          `json:"pipeline_node_id"`
	OperatorVersionID  string          `json:"operator_version_id"`
	Name               string          `json:"name" binding:"required"`
	RuleMode           string          `json:"rule_mode" binding:"required"`
	Params             json.RawMessage `json:"params" binding:"required"`
	NodeParamsOverride json.RawMessage `json:"node_params_override"`
	ScheduleID         string          `json:"schedule_id"`
	RecordVideo        bool            `json:"record_video"`
	VideoPreSeconds    *int32          `json:"video_pre_seconds"`
	VideoPostSeconds   *int32          `json:"video_post_seconds"`
	Enabled            *bool           `json:"enabled"`
	ChannelIDs         []string        `json:"channel_ids"`
}

type updateRuleRequest struct {
	ROIID              string          `json:"roi_id"`
	BehaviorTemplateID string          `json:"behavior_template_id"`
	PipelineNodeID     string          `json:"pipeline_node_id"`
	OperatorVersionID  string          `json:"operator_version_id"`
	Name               string          `json:"name" binding:"required"`
	RuleMode           string          `json:"rule_mode" binding:"required"`
	Params             json.RawMessage `json:"params" binding:"required"`
	NodeParamsOverride json.RawMessage `json:"node_params_override"`
	ScheduleID         string          `json:"schedule_id"`
	RecordVideo        bool            `json:"record_video"`
	VideoPreSeconds    *int32          `json:"video_pre_seconds"`
	VideoPostSeconds   *int32          `json:"video_post_seconds"`
	Enabled            bool            `json:"enabled"`
	ChannelIDs         []string        `json:"channel_ids"`
}

func isValidRuleMode(mode string) bool {
	return mode == domain.RuleModeAnomalyDetect ||
		mode == domain.RuleModeCountThreshold ||
		mode == domain.RuleModeAbsenceDetect ||
		mode == domain.RuleModeSOPSequence
}

type sopStepValidationSpec struct {
	StepID         string   `json:"step_id"`
	Name           string   `json:"name"`
	Labels         []string `json:"labels"`
	ROIID          string   `json:"roi_id"`
	MinConfidence  float64  `json:"min_confidence"`
	HitPoint       string   `json:"hit_point"`
	MinDwellFrames int      `json:"min_dwell_frames"`
	MaxWaitSeconds int      `json:"max_wait_seconds"`
	Required       *bool    `json:"required"`
}

type sopParamsValidationSpec struct {
	TriggerMode    string                  `json:"trigger_mode"`
	ViolationTypes []string                `json:"violation_types"`
	Steps          []sopStepValidationSpec `json:"steps"`
}

func validateSOPSequenceParams(raw json.RawMessage, validCameraROIIDs map[uuid.UUID]struct{}) error {
	var spec sopParamsValidationSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return domain.NewInvalidArgumentError("invalid sop_sequence params json", err)
	}
	if spec.TriggerMode != "" && spec.TriggerMode != "first_step" && spec.TriggerMode != "zone_entry" {
		return domain.NewInvalidArgumentError("sop_sequence trigger_mode must be first_step or zone_entry", nil)
	}
	for _, vt := range spec.ViolationTypes {
		if vt != "missing_step" && vt != "out_of_order" && vt != "step_timeout" {
			return domain.NewInvalidArgumentError(fmt.Sprintf("invalid sop violation_type %q", vt), nil)
		}
	}
	if len(spec.Steps) == 0 {
		return domain.NewInvalidArgumentError("sop_sequence requires at least 1 step", nil)
	}
	seenIDs := make(map[string]struct{}, len(spec.Steps))
	requiredCount := 0
	for i, s := range spec.Steps {
		sid := strings.TrimSpace(s.StepID)
		if sid == "" {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].step_id is required", i), nil)
		}
		if _, dup := seenIDs[sid]; dup {
			return domain.NewInvalidArgumentError(fmt.Sprintf("duplicate step_id %q", sid), nil)
		}
		seenIDs[sid] = struct{}{}
		if strings.TrimSpace(s.Name) == "" {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].name is required", i), nil)
		}
		if len(s.Labels) == 0 {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].labels cannot be empty", i), nil)
		}
		if s.MinConfidence < 0 || s.MinConfidence > 1 {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].min_confidence must be within [0, 1]", i), nil)
		}
		if s.HitPoint != "" &&
			s.HitPoint != domain.HitPointCenter &&
			s.HitPoint != domain.HitPointBottomCenter &&
			s.HitPoint != domain.HitPointBBoxIntersect {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].hit_point is invalid", i), nil)
		}
		if s.MinDwellFrames < 0 || s.MaxWaitSeconds < 0 {
			return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d] dwell/wait values must be >= 0", i), nil)
		}
		if rawROI := strings.TrimSpace(s.ROIID); rawROI != "" {
			rid, err := uuid.Parse(rawROI)
			if err != nil {
				return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].roi_id is invalid uuid", i), err)
			}
			if validCameraROIIDs != nil {
				if _, ok := validCameraROIIDs[rid]; !ok {
					return domain.NewInvalidArgumentError(fmt.Sprintf("steps[%d].roi_id does not belong to this camera", i), nil)
				}
			}
		}
		if s.Required == nil || *s.Required {
			requiredCount++
		}
	}
	if requiredCount == 0 {
		return domain.NewInvalidArgumentError("sop_sequence must contain at least 1 required step", nil)
	}
	return nil
}

func parseOptionalUUID(raw string) (uuid.NullUUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return uuid.NullUUID{}, nil
	}
	id, err := uuid.Parse(trimmed)
	if err != nil {
		return uuid.NullUUID{}, err
	}
	return uuid.NullUUID{UUID: id, Valid: true}, nil
}

func toNullableText(s string) pgtype.Text {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return pgtype.Text{Valid: false}
	}
	return pgtype.Text{String: trimmed, Valid: true}
}

func parseUUIDSlice(raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// ListByCamera returns all rules configured under a camera (enforcing workshop scope).
func (h *RulesHandler) ListByCamera(c *gin.Context) {
	camID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid camera id", err))
		return
	}
	scope, scopeErr := resolveRequestScope(c, h.store)
	if scopeErr != nil {
		respondErr(c, scopeErr)
		return
	}
	if !scope.Unrestricted {
		cam, camErr := h.store.Queries().GetCameraByID(c.Request.Context(), camID)
		if camErr != nil {
			respondErr(c, camErr)
			return
		}
		if !scope.AllowsZone(cam.ZoneID) {
			respondErr(c, domain.NewForbiddenError("camera outside assigned workshops", nil))
			return
		}
	}
	rules, err := h.store.Queries().ListRulesByCamera(c.Request.Context(), camID)
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, rules)
}

// Create creates a new camera rule and automatically recompiles the camera's standard-mode DAG pipeline.
func (h *RulesHandler) Create(c *gin.Context) {
	camID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid camera id", err))
		return
	}
	var req createRuleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule payload", err))
		return
	}
	if !isValidRuleMode(req.RuleMode) {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule_mode", nil))
		return
	}
	ctx := c.Request.Context()
	if req.RuleMode == domain.RuleModeSOPSequence {
		camROIs, roiErr := h.store.Queries().ListCameraROIsByCamera(ctx, camID)
		if roiErr != nil {
			respondErr(c, roiErr)
			return
		}
		roiSet := make(map[uuid.UUID]struct{}, len(camROIs))
		for _, r := range camROIs {
			roiSet[r.ID] = struct{}{}
		}
		if valErr := validateSOPSequenceParams(req.Params, roiSet); valErr != nil {
			respondErr(c, valErr)
			return
		}
	}
	scheduleID, err := parseOptionalUUID(req.ScheduleID)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid schedule_id", err))
		return
	}
	roiID, err := uuid.Parse(req.ROIID)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid roi_id", err))
		return
	}
	tplID, err := parseOptionalUUID(req.BehaviorTemplateID)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid behavior_template_id", err))
		return
	}
	opVerID, err := parseOptionalUUID(req.OperatorVersionID)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator_version_id", err))
		return
	}
	channelIDs, err := parseUUIDSlice(req.ChannelIDs)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid channel_ids", err))
		return
	}

	preSec := int32(5)
	if req.VideoPreSeconds != nil && *req.VideoPreSeconds >= 0 {
		preSec = *req.VideoPreSeconds
	}
	postSec := int32(5)
	if req.VideoPostSeconds != nil && *req.VideoPostSeconds >= 0 {
		postSec = *req.VideoPostSeconds
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	var created sqlcgen.CameraRule
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		var txErr error
		created, txErr = q.CreateCameraRule(ctx, sqlcgen.CreateCameraRuleParams{
			ID:                 uuid.Must(uuid.NewV7()),
			CameraID:           camID,
			RoiID:              roiID,
			BehaviorTemplateID: tplID,
			PipelineNodeID:     strings.TrimSpace(req.PipelineNodeID),
			OperatorVersionID:  opVerID,
			Name:               req.Name,
			RuleMode:           req.RuleMode,
			Params:             req.Params,
			NodeParamsOverride: defaultJSONObject(req.NodeParamsOverride),
			ScheduleID:         scheduleID,
			RecordVideo:        req.RecordVideo,
			VideoPreSeconds:    preSec,
			VideoPostSeconds:   postSec,
			Enabled:            enabled,
		})
		if txErr != nil {
			return txErr
		}
		for _, chID := range channelIDs {
			if txErr = q.LinkRuleAlarmChannel(ctx, sqlcgen.LinkRuleAlarmChannelParams{
				RuleID:    created.ID,
				ChannelID: chID,
			}); txErr != nil {
				return txErr
			}
		}
		return nil
	}); err != nil {
		respondErr(c, err)
		return
	}

	if syncErr := h.syncStandardCameraPipeline(ctx, camID); syncErr != nil {
		respondErr(c, syncErr)
		return
	}
	emitConfigEvent(ctx, h.pub, h.log, "rule", "created", created.ID.String())
	recordAudit(c, h.store, h.log, "rule.create", "rule", created.ID.String(), "Created rule "+created.Name, map[string]any{"rule_mode": created.RuleMode, "camera_id": created.CameraID.String()})
	respondCreated(c, created)
}

// Update modifies an existing rule and recompiles the camera's standard-mode DAG pipeline.
func (h *RulesHandler) Update(c *gin.Context) {
	ruleID, err := uuid.Parse(c.Param("rule_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule id", err))
		return
	}
	var req updateRuleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule update payload", err))
		return
	}
	if !isValidRuleMode(req.RuleMode) {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule_mode", nil))
		return
	}
	ctx := c.Request.Context()
	existingRule, err := h.store.Queries().GetCameraRuleByID(ctx, ruleID)
	if err != nil {
		respondErr(c, err)
		return
	}
	if req.RuleMode == domain.RuleModeSOPSequence {
		camROIs, roiErr := h.store.Queries().ListCameraROIsByCamera(ctx, existingRule.CameraID)
		if roiErr != nil {
			respondErr(c, roiErr)
			return
		}
		roiSet := make(map[uuid.UUID]struct{}, len(camROIs))
		for _, r := range camROIs {
			roiSet[r.ID] = struct{}{}
		}
		if valErr := validateSOPSequenceParams(req.Params, roiSet); valErr != nil {
			respondErr(c, valErr)
			return
		}
	}
	roiID := existingRule.RoiID
	if strings.TrimSpace(req.ROIID) != "" {
		parsed, pErr := uuid.Parse(req.ROIID)
		if pErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid roi_id", pErr))
			return
		}
		roiID = parsed
	}
	tplID := existingRule.BehaviorTemplateID
	if req.BehaviorTemplateID != "" {
		tplID, err = parseOptionalUUID(req.BehaviorTemplateID)
		if err != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid behavior_template_id", err))
			return
		}
	}
	opVerID := existingRule.OperatorVersionID
	if req.OperatorVersionID != "" {
		opVerID, err = parseOptionalUUID(req.OperatorVersionID)
		if err != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid operator_version_id", err))
			return
		}
	}
	scheduleID, err := parseOptionalUUID(req.ScheduleID)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid schedule_id", err))
		return
	}
	channelIDs, err := parseUUIDSlice(req.ChannelIDs)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid channel_ids", err))
		return
	}

	preSec := existingRule.VideoPreSeconds
	if req.VideoPreSeconds != nil && *req.VideoPreSeconds >= 0 {
		preSec = *req.VideoPreSeconds
	}
	postSec := existingRule.VideoPostSeconds
	if req.VideoPostSeconds != nil && *req.VideoPostSeconds >= 0 {
		postSec = *req.VideoPostSeconds
	}
	nodeOverride := existingRule.NodeParamsOverride
	if len(req.NodeParamsOverride) > 0 {
		nodeOverride = defaultJSONObject(req.NodeParamsOverride)
	}
	pipeNodeID := existingRule.PipelineNodeID
	if strings.TrimSpace(req.PipelineNodeID) != "" {
		pipeNodeID = strings.TrimSpace(req.PipelineNodeID)
	}

	var updated sqlcgen.CameraRule
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		var txErr error
		updated, txErr = q.UpdateCameraRule(ctx, sqlcgen.UpdateCameraRuleParams{
			ID:                 ruleID,
			RoiID:              roiID,
			BehaviorTemplateID: tplID,
			PipelineNodeID:     pipeNodeID,
			OperatorVersionID:  opVerID,
			Name:               req.Name,
			RuleMode:           req.RuleMode,
			Params:             req.Params,
			NodeParamsOverride: nodeOverride,
			ScheduleID:         scheduleID,
			RecordVideo:        req.RecordVideo,
			VideoPreSeconds:    preSec,
			VideoPostSeconds:   postSec,
			Enabled:            req.Enabled,
		})
		if txErr != nil {
			return txErr
		}
		if req.ChannelIDs != nil {
			if txErr = q.ClearRuleAlarmChannels(ctx, ruleID); txErr != nil {
				return txErr
			}
			for _, chID := range channelIDs {
				if txErr = q.LinkRuleAlarmChannel(ctx, sqlcgen.LinkRuleAlarmChannelParams{
					RuleID:    ruleID,
					ChannelID: chID,
				}); txErr != nil {
					return txErr
				}
			}
		}
		return nil
	}); err != nil {
		respondErr(c, err)
		return
	}

	if syncErr := h.syncStandardCameraPipeline(ctx, updated.CameraID); syncErr != nil {
		respondErr(c, syncErr)
		return
	}
	emitConfigEvent(ctx, h.pub, h.log, "rule", "updated", updated.ID.String())
	recordAudit(c, h.store, h.log, "rule.update", "rule", updated.ID.String(), "Updated rule "+updated.Name, map[string]any{"rule_mode": updated.RuleMode, "enabled": updated.Enabled})
	respondOK(c, updated)
}

// Delete removes a rule and recompiles the camera's standard-mode DAG pipeline.
func (h *RulesHandler) Delete(c *gin.Context) {
	ruleID, err := uuid.Parse(c.Param("rule_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid rule id", err))
		return
	}
	ctx := c.Request.Context()
	existing, _ := h.store.Queries().GetCameraRuleByID(ctx, ruleID)
	if err := h.store.Queries().DeleteCameraRule(ctx, ruleID); err != nil {
		respondErr(c, err)
		return
	}
	if existing.CameraID != uuid.Nil {
		if syncErr := h.syncStandardCameraPipeline(ctx, existing.CameraID); syncErr != nil {
			respondErr(c, syncErr)
			return
		}
	}
	emitConfigEvent(ctx, h.pub, h.log, "rule", "deleted", ruleID.String())
	recordAudit(c, h.store, h.log, "rule.delete", "rule", ruleID.String(), "Deleted rule", nil)
	respondOK(c, gin.H{"deleted": true})
}

// syncStandardCameraPipeline automatically compiles all enabled template-backed rules for a camera
// into a single deduplicated DAG whenever the camera is in standard mode (preserving advanced mode untouched).
func (h *RulesHandler) syncStandardCameraPipeline(ctx context.Context, camID uuid.UUID) error {
	existingPipe, pipeErr := h.store.Queries().GetCameraPipelineByCameraID(ctx, camID)
	if pipeErr == nil && existingPipe.Mode == "advanced" {
		return nil
	}
	if pipeErr != nil && !errors.Is(pipeErr, pgx.ErrNoRows) {
		return pipeErr
	}

	camRules, err := h.store.Queries().ListRulesByCamera(ctx, camID)
	if err != nil {
		return err
	}
	bindings := make([]dagcompiler.RuleBindingInput, 0)
	for _, r := range camRules {
		if !r.Enabled || !r.BehaviorTemplateID.Valid {
			continue
		}
		var rp struct {
			MinConfidence float64 `json:"min_confidence"`
		}
		_ = json.Unmarshal(r.Params, &rp)
		var override map[string]any
		_ = json.Unmarshal(r.NodeParamsOverride, &override)
		bindings = append(bindings, dagcompiler.RuleBindingInput{
			RuleID:             r.ID,
			ROIID:              r.RoiID,
			BehaviorTemplateID: r.BehaviorTemplateID.UUID,
			MinConfidence:      rp.MinConfidence,
			NodeParamsOverride: override,
		})
	}

	if len(bindings) == 0 {
		if pipeErr == nil {
			if _, err := h.store.Queries().UpsertCameraPipeline(ctx, sqlcgen.UpsertCameraPipelineParams{
				CameraID:                   camID,
				Mode:                       "standard",
				DagSpec:                    json.RawMessage(`{"target_fps":5,"nodes":[],"edges":[]}`),
				RequiredOperatorVersionIds: []uuid.UUID{},
				ScheduleMode:               existingPipe.ScheduleMode,
				PinnedNodeID:               existingPipe.PinnedNodeID,
				Enabled:                    false,
			}); err != nil {
				return err
			}
		}
		return nil
	}

	templates, err := loadBehaviorTemplateSpecs(ctx, h.store)
	if err != nil {
		return err
	}
	activeByKey, err := loadActiveOperatorMetaByKey(ctx, h.store)
	if err != nil {
		return err
	}
	compiled, err := dagcompiler.CompileStandardPipeline(dagcompiler.StandardCompileInput{
		Rules:            bindings,
		Templates:        templates,
		ActiveOpsByKey:   activeByKey,
		DefaultTargetFPS: 5,
	})
	if err != nil {
		return domain.NewInvalidArgumentError("compile standard camera pipeline: "+err.Error(), err)
	}

	dagJSON, _ := json.Marshal(compiled.DAG)
	schedMode := "auto"
	var pinnedNode pgtype.Text
	if existingPipe.CameraID != uuid.Nil {
		schedMode = existingPipe.ScheduleMode
		pinnedNode = existingPipe.PinnedNodeID
	}
	return h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if _, err := q.UpsertCameraPipeline(ctx, sqlcgen.UpsertCameraPipelineParams{
			CameraID:                   camID,
			Mode:                       "standard",
			DagSpec:                    dagJSON,
			RequiredOperatorVersionIds: compiled.RequiredOperatorVersionIDs,
			ScheduleMode:               schedMode,
			PinnedNodeID:               pinnedNode,
			Enabled:                    true,
		}); err != nil {
			return err
		}

		// Backfill resolved pipeline_node_id & operator_version_id onto each rule for exact ingest routing.
		for _, r := range camRules {
			nodeID := compiled.RuleOutputNodeID[r.ID]
			opVerID := compiled.RuleOutputOpVersionID[r.ID]
			if nodeID == "" {
				continue
			}
			if _, err := q.UpdateCameraRule(ctx, sqlcgen.UpdateCameraRuleParams{
				ID:                 r.ID,
				RoiID:              r.RoiID,
				BehaviorTemplateID: r.BehaviorTemplateID,
				PipelineNodeID:     nodeID,
				OperatorVersionID:  uuid.NullUUID{UUID: opVerID, Valid: opVerID != uuid.Nil},
				Name:               r.Name,
				RuleMode:           r.RuleMode,
				Params:             r.Params,
				NodeParamsOverride: r.NodeParamsOverride,
				ScheduleID:         r.ScheduleID,
				RecordVideo:        r.RecordVideo,
				VideoPreSeconds:    r.VideoPreSeconds,
				VideoPostSeconds:   r.VideoPostSeconds,
				Enabled:            r.Enabled,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
