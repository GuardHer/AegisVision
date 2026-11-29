package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aegisvision/backend/internal/dagcompiler"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

// PipelinesHandler manages single-camera DAG pipeline configurations and standard-mode compilation previews.
type PipelinesHandler struct {
	store *postgres.Store
	pub   EventPublisher
	log   *slog.Logger
}

// NewPipelinesHandler constructs a PipelinesHandler.
func NewPipelinesHandler(store *postgres.Store, pub EventPublisher, log *slog.Logger) *PipelinesHandler {
	return &PipelinesHandler{store: store, pub: pub, log: log}
}

type savePipelineRequest struct {
	Mode         string              `json:"mode"`
	DAGSpec      dagcompiler.DAGSpec `json:"dag_spec" binding:"required"`
	ScheduleMode string              `json:"schedule_mode"`
	PinnedNodeID string              `json:"pinned_node_id"`
	Enabled      *bool               `json:"enabled"`
}

type compilePreviewRequest struct {
	Behaviors []struct {
		ROIID              string         `json:"roi_id"`
		BehaviorTemplateID string         `json:"behavior_template_id" binding:"required"`
		MinConfidence      float64        `json:"min_confidence"`
		NodeParamsOverride map[string]any `json:"node_params_override"`
	} `json:"behaviors"`
}

// GetPipeline returns the camera's active single-camera DAG pipeline (or a clean empty default).
func (h *PipelinesHandler) GetPipeline(c *gin.Context) {
	camID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid camera id", err))
		return
	}
	pipe, err := h.store.Queries().GetCameraPipelineByCameraID(c.Request.Context(), camID)
	if errors.Is(err, pgx.ErrNoRows) {
		respondOK(c, gin.H{
			"camera_id":                     camID,
			"mode":                          "standard",
			"dag_spec":                      dagcompiler.DAGSpec{TargetFPS: 5, Nodes: []dagcompiler.DAGNode{}, Edges: []dagcompiler.DAGEdge{}},
			"required_operator_version_ids": []uuid.UUID{},
			"schedule_mode":                 "auto",
			"pinned_node_id":                "",
			"config_version":                0,
			"enabled":                       false,
		})
		return
	}
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, pipe)
}

// SavePipeline validates a camera DAG (acyclicity + port types + operator existence),
// upserts camera_pipelines incrementing config_version, and notifies scheduler for zero-downtime hot-swap.
func (h *PipelinesHandler) SavePipeline(c *gin.Context) {
	camID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid camera id", err))
		return
	}
	var req savePipelineRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid pipeline payload", err))
		return
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "advanced"
	}
	if mode != "standard" && mode != "advanced" {
		respondErr(c, domain.NewInvalidArgumentError("mode must be standard or advanced", nil))
		return
	}
	schedMode := strings.TrimSpace(req.ScheduleMode)
	if schedMode == "" {
		schedMode = "auto"
	}
	if schedMode != "auto" && schedMode != "pinned" {
		respondErr(c, domain.NewInvalidArgumentError("schedule_mode must be auto or pinned", nil))
		return
	}
	if schedMode == "pinned" && strings.TrimSpace(req.PinnedNodeID) == "" {
		respondErr(c, domain.NewInvalidArgumentError("pinned_node_id is required when schedule_mode=pinned", nil))
		return
	}

	ctx := c.Request.Context()
	if len(req.DAGSpec.Nodes) > 0 {
		opsByVer, err := loadOperatorVersionMetaByID(ctx, h.store)
		if err != nil {
			respondErr(c, err)
			return
		}
		if valErr := dagcompiler.ValidateDAGSpec(req.DAGSpec, opsByVer); valErr != nil {
			respondErr(c, domain.NewInvalidArgumentError(valErr.Error(), valErr))
			return
		}
	}

	if req.DAGSpec.TargetFPS <= 0 {
		req.DAGSpec.TargetFPS = 5
	}
	dagJSON, _ := json.Marshal(req.DAGSpec)
	reqOpIDs := dagcompiler.ExtractRequiredOperatorVersionIDs(req.DAGSpec)
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	pipe, err := h.store.Queries().UpsertCameraPipeline(ctx, sqlcgen.UpsertCameraPipelineParams{
		CameraID:                   camID,
		Mode:                       mode,
		DagSpec:                    dagJSON,
		RequiredOperatorVersionIds: reqOpIDs,
		ScheduleMode:               schedMode,
		PinnedNodeID:               toNullableText(req.PinnedNodeID),
		Enabled:                    enabled,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(ctx, h.pub, h.log, "camera_pipeline", "updated", camID.String())
	recordAudit(c, h.store, h.log, "pipeline.save", "camera", camID.String(), "Saved camera DAG pipeline", map[string]any{"mode": mode, "config_version": pipe.ConfigVersion})
	respondOK(c, pipe)
}

// CompilePreview compiles standard-mode behavior selections into a deduplicated DAG preview without persisting.
func (h *PipelinesHandler) CompilePreview(c *gin.Context) {
	var req compilePreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid compile preview payload", err))
		return
	}
	ctx := c.Request.Context()
	templates, err := loadBehaviorTemplateSpecs(ctx, h.store)
	if err != nil {
		respondErr(c, err)
		return
	}
	activeByKey, err := loadActiveOperatorMetaByKey(ctx, h.store)
	if err != nil {
		respondErr(c, err)
		return
	}

	bindings := make([]dagcompiler.RuleBindingInput, 0, len(req.Behaviors))
	for _, b := range req.Behaviors {
		tplID, err := uuid.Parse(b.BehaviorTemplateID)
		if err != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid behavior_template_id", err))
			return
		}
		roiID, _ := uuid.Parse(b.ROIID)
		bindings = append(bindings, dagcompiler.RuleBindingInput{
			RuleID:             uuid.Must(uuid.NewV7()),
			ROIID:              roiID,
			BehaviorTemplateID: tplID,
			MinConfidence:      b.MinConfidence,
			NodeParamsOverride: b.NodeParamsOverride,
		})
	}

	compiled, err := dagcompiler.CompileStandardPipeline(dagcompiler.StandardCompileInput{
		Rules:            bindings,
		Templates:        templates,
		ActiveOpsByKey:   activeByKey,
		DefaultTargetFPS: 5,
	})
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError(err.Error(), err))
		return
	}
	respondOK(c, gin.H{
		"dag_spec":                      compiled.DAG,
		"required_operator_version_ids": compiled.RequiredOperatorVersionIDs,
		"dedup_saved_count":             compiled.DedupSavedCount,
		"shared_operator_keys":          compiled.SharedOperatorKeys,
	})
}

func loadOperatorVersionMetaByID(ctx context.Context, store *postgres.Store) (map[uuid.UUID]dagcompiler.OperatorVersionMeta, error) {
	ops, err := store.Queries().ListOperators(ctx, toNullableText(""))
	if err != nil {
		return nil, err
	}
	opByID := make(map[uuid.UUID]sqlcgen.Operator, len(ops))
	for _, o := range ops {
		opByID[o.ID] = o
	}
	vers, err := store.Queries().ListAllOperatorVersions(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]dagcompiler.OperatorVersionMeta, len(vers))
	for _, v := range vers {
		parent := opByID[v.OperatorID]
		out[v.ID] = toOpVersionMeta(parent, v)
	}
	return out, nil
}

func loadActiveOperatorMetaByKey(ctx context.Context, store *postgres.Store) (map[string]dagcompiler.OperatorVersionMeta, error) {
	ops, err := store.Queries().ListOperators(ctx, toNullableText(""))
	if err != nil {
		return nil, err
	}
	opByID := make(map[uuid.UUID]sqlcgen.Operator, len(ops))
	for _, o := range ops {
		opByID[o.ID] = o
	}
	vers, err := store.Queries().ListAllOperatorVersions(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]dagcompiler.OperatorVersionMeta)
	for _, v := range vers {
		if v.Status != "active" {
			continue
		}
		parent, ok := opByID[v.OperatorID]
		if !ok {
			continue
		}
		// ListAllOperatorVersions is ordered newest-first; keep newest active version per operator_key.
		if _, exists := out[parent.OperatorKey]; !exists {
			out[parent.OperatorKey] = toOpVersionMeta(parent, v)
		}
	}
	return out, nil
}

func toOpVersionMeta(parent sqlcgen.Operator, v sqlcgen.OperatorVersion) dagcompiler.OperatorVersionMeta {
	var ioSpec domain.IOSpec
	_ = json.Unmarshal(parent.IoSpec, &ioSpec)
	var deps []domain.DependencySpec
	_ = json.Unmarshal(parent.DependsOn, &deps)
	var paramsSchema []domain.ParamSpec
	_ = json.Unmarshal(v.ParamsSchema, &paramsSchema)
	var defaultParams map[string]any
	_ = json.Unmarshal(v.DefaultParams, &defaultParams)
	return dagcompiler.OperatorVersionMeta{
		VersionID:       v.ID,
		OperatorID:      parent.ID,
		OperatorKey:     parent.OperatorKey,
		OperatorName:    parent.Name,
		Version:         v.Version,
		Role:            parent.Role,
		IOSpec:          ioSpec,
		DependsOn:       deps,
		ParamsSchema:    paramsSchema,
		DefaultParams:   defaultParams,
		BaseVRAMMB:      int(v.BaseVramMb),
		PerStreamVRAMMB: int(v.PerStreamVramMb),
	}
}

func loadBehaviorTemplateSpecs(ctx context.Context, store *postgres.Store) (map[uuid.UUID]dagcompiler.BehaviorTemplateSpec, error) {
	rows, err := store.Queries().ListBehaviorTemplates(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]dagcompiler.BehaviorTemplateSpec, len(rows))
	for _, r := range rows {
		var bp dagcompiler.BlueprintSpec
		_ = json.Unmarshal(r.DagBlueprint, &bp)
		var labels []string
		_ = json.Unmarshal(r.OutputLabels, &labels)
		out[r.ID] = dagcompiler.BehaviorTemplateSpec{
			ID:              r.ID,
			TemplateKey:     r.TemplateKey,
			Name:            r.Name,
			Blueprint:       bp,
			DefaultRuleMode: r.DefaultRuleMode,
			OutputLabels:    labels,
		}
	}
	return out, nil
}
