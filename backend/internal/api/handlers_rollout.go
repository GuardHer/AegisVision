package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/dagcompiler"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

type manifestPort struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Labels   []string `json:"labels"`
	Required bool     `json:"required"`
}

type manifestLite struct {
	IOSpec struct {
		Inputs  []manifestPort `json:"inputs"`
		Outputs []manifestPort `json:"outputs"`
	} `json:"io_spec"`
}

type paramSchemaLite struct {
	Key     string `json:"key"`
	Label   any    `json:"label"`
	LabelEn string `json:"label_en,omitempty"`
	Type    string `json:"type"`
	Default any    `json:"default,omitempty"`
	Min     any    `json:"min,omitempty"`
	Max     any    `json:"max,omitempty"`
	Step    any    `json:"step,omitempty"`
	Unit    string `json:"unit,omitempty"`
}

// RolloutAffectedCamera describes one camera impacted by an operator version rollout.
type RolloutAffectedCamera struct {
	CameraID       uuid.UUID `json:"camera_id"`
	CameraName     string    `json:"camera_name"`
	Mode           string    `json:"mode"`
	CurrentVersion string    `json:"current_version"`
	Compatible     bool      `json:"compatible"`
	Issues         []string  `json:"issues"`
}

// RolloutPreviewResponse summarizes schema compatibility and affected cameras before executing a rollout.
type RolloutPreviewResponse struct {
	TargetVersionID uuid.UUID               `json:"target_version_id"`
	TargetVersion   string                  `json:"target_version"`
	OperatorKey     string                  `json:"operator_key"`
	OperatorName    string                  `json:"operator_name"`
	Compatible      bool                    `json:"compatible"`
	BreakingReasons []string                `json:"breaking_reasons"`
	AddedParams     []paramSchemaLite       `json:"added_params"`
	RemovedParams   []string                `json:"removed_params"`
	AffectedCameras []RolloutAffectedCamera `json:"affected_cameras"`
}

type rolloutVersionRequest struct {
	CameraIDs      []string       `json:"camera_ids"`
	ParamOverrides map[string]any `json:"param_overrides"`
	Force          bool           `json:"force"`
}

func parseManifestLite(raw json.RawMessage) manifestLite {
	var m manifestLite
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func parseParamsSchemaLite(raw json.RawMessage) []paramSchemaLite {
	var list []paramSchemaLite
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &list)
	}
	return list
}

func collectSupportedLabels(m manifestLite) map[string]struct{} {
	out := make(map[string]struct{})
	for _, p := range m.IOSpec.Outputs {
		for _, lbl := range p.Labels {
			if lbl != "" {
				out[lbl] = struct{}{}
			}
		}
	}
	return out
}

// diffOperatorSchemas compares oldVer and targetVer params_schema and checks camera-level I/O + label compatibility.
func checkCameraUpgradeCompatibility(
	oldVer sqlcgen.OperatorVersion,
	targetVer sqlcgen.OperatorVersion,
	dag dagcompiler.DAGSpec,
	camRules []sqlcgen.CameraRule,
) (issues []string) {
	oldM := parseManifestLite(oldVer.ManifestJson)
	newM := parseManifestLite(targetVer.ManifestJson)

	oldInputs := make(map[string]manifestPort, len(oldM.IOSpec.Inputs))
	for _, p := range oldM.IOSpec.Inputs {
		oldInputs[p.Name] = p
	}
	newOutputs := make(map[string]manifestPort, len(newM.IOSpec.Outputs))
	for _, p := range newM.IOSpec.Outputs {
		newOutputs[p.Name] = p
	}
	newLabels := collectSupportedLabels(newM)

	// Find DAG nodes using oldVer on this camera.
	nodeIDs := make(map[string]struct{})
	for _, n := range dag.Nodes {
		if n.OperatorVersionID == oldVer.ID {
			nodeIDs[n.NodeID] = struct{}{}
		}
	}

	// 1. Check newly added required non-image input ports that have no incoming edge.
	for _, inp := range newM.IOSpec.Inputs {
		if !inp.Required || inp.Type == "image" {
			continue
		}
		if _, existed := oldInputs[inp.Name]; !existed {
			// Check whether every node already receives an edge on this port.
			missing := false
			for nid := range nodeIDs {
				connected := false
				for _, e := range dag.Edges {
					if e.ToNodeID == nid && e.ToPort == inp.Name {
						connected = true
						break
					}
				}
				if !connected {
					missing = true
					break
				}
			}
			if missing {
				issues = append(issues, fmt.Sprintf("新增必填输入端口 %q，需在行为模板或专业模式中连线", inp.Name))
			}
		}
	}

	// 2. Check outgoing edges referencing removed output ports.
	for _, e := range dag.Edges {
		if _, ok := nodeIDs[e.FromNodeID]; !ok {
			continue
		}
		if len(newOutputs) > 0 && e.FromPort != "" {
			if _, exists := newOutputs[e.FromPort]; !exists {
				issues = append(issues, fmt.Sprintf("下游依赖的输出端口 %q 在新版本中已移除", e.FromPort))
			}
		}
	}

	// 3. Check camera rules whose trigger labels are no longer emitted by targetVer.
	if len(newLabels) > 0 {
		for _, r := range camRules {
			if !r.Enabled {
				continue
			}
			matchesVer := r.OperatorVersionID.Valid && r.OperatorVersionID.UUID == oldVer.ID
			_, matchesNode := nodeIDs[r.PipelineNodeID]
			if !matchesVer && !matchesNode {
				continue
			}
			var rp struct {
				Labels []string `json:"labels"`
			}
			_ = json.Unmarshal(r.Params, &rp)
			for _, lbl := range rp.Labels {
				if _, ok := newLabels[lbl]; !ok {
					issues = append(issues, fmt.Sprintf("规则「%s」依赖标签 %q，但新版本输出标签已变更", r.Name, lbl))
				}
			}
		}
	}

	return issues
}

func computeParamDiff(oldVers []sqlcgen.OperatorVersion, targetVer sqlcgen.OperatorVersion) ([]paramSchemaLite, []string) {
	targetParams := parseParamsSchemaLite(targetVer.ParamsSchema)
	targetKeySet := make(map[string]struct{}, len(targetParams))
	for _, p := range targetParams {
		targetKeySet[p.Key] = struct{}{}
	}

	oldKeySet := make(map[string]struct{})
	for _, ov := range oldVers {
		for _, p := range parseParamsSchemaLite(ov.ParamsSchema) {
			oldKeySet[p.Key] = struct{}{}
		}
	}

	added := make([]paramSchemaLite, 0)
	for _, p := range targetParams {
		if _, existed := oldKeySet[p.Key]; !existed {
			added = append(added, p)
		}
	}
	removed := make([]string, 0)
	for k := range oldKeySet {
		if _, stillExists := targetKeySet[k]; !stillExists {
			removed = append(removed, k)
		}
	}
	sort.Strings(removed)
	return added, removed
}

// RolloutPreview performs a dry-run compatibility check and lists all cameras using older versions of the operator.
func (h *OperatorsHandler) RolloutPreview(c *gin.Context) {
	verID, err := uuid.Parse(c.Param("version_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid version id", err))
		return
	}
	ctx := c.Request.Context()
	targetVer, err := h.store.Queries().GetOperatorVersionByID(ctx, verID)
	if err != nil {
		respondErr(c, err)
		return
	}
	parentOp, err := h.store.Queries().GetOperatorByID(ctx, targetVer.OperatorID)
	if err != nil {
		respondErr(c, err)
		return
	}
	siblings, err := h.store.Queries().ListOperatorVersionsByOperator(ctx, targetVer.OperatorID)
	if err != nil {
		respondErr(c, err)
		return
	}
	oldByID := make(map[uuid.UUID]sqlcgen.OperatorVersion, len(siblings))
	oldList := make([]sqlcgen.OperatorVersion, 0, len(siblings))
	for _, s := range siblings {
		if s.ID != targetVer.ID {
			oldByID[s.ID] = s
			oldList = append(oldList, s)
		}
	}

	addedParams, removedParams := computeParamDiff(oldList, targetVer)
	resp := RolloutPreviewResponse{
		TargetVersionID: targetVer.ID,
		TargetVersion:   targetVer.Version,
		OperatorKey:     parentOp.OperatorKey,
		OperatorName:    parentOp.Name,
		Compatible:      true,
		BreakingReasons: []string{},
		AddedParams:     addedParams,
		RemovedParams:   removedParams,
		AffectedCameras: []RolloutAffectedCamera{},
	}
	if len(oldByID) == 0 {
		respondOK(c, resp)
		return
	}

	cams, _ := h.store.Queries().ListCameras(ctx)
	camNames := make(map[uuid.UUID]string, len(cams))
	for _, cm := range cams {
		camNames[cm.ID] = cm.Name
	}

	pipelines, err := h.store.Queries().ListAllCameraPipelines(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}

	reasonDedup := make(map[string]struct{})
	for _, p := range pipelines {
		var dag dagcompiler.DAGSpec
		if uErr := json.Unmarshal(p.DagSpec, &dag); uErr != nil {
			continue
		}
		var matchedOld *sqlcgen.OperatorVersion
		for _, n := range dag.Nodes {
			if ov, ok := oldByID[n.OperatorVersionID]; ok {
				ovCopy := ov
				matchedOld = &ovCopy
				break
			}
		}
		if matchedOld == nil {
			continue
		}
		camRules, _ := h.store.Queries().ListRulesByCamera(ctx, p.CameraID)
		issues := checkCameraUpgradeCompatibility(*matchedOld, targetVer, dag, camRules)
		camCompat := len(issues) == 0
		if !camCompat {
			resp.Compatible = false
			for _, iss := range issues {
				if _, seen := reasonDedup[iss]; !seen {
					reasonDedup[iss] = struct{}{}
					resp.BreakingReasons = append(resp.BreakingReasons, iss)
				}
			}
		}
		name := camNames[p.CameraID]
		if name == "" {
			name = p.CameraID.String()
		}
		resp.AffectedCameras = append(resp.AffectedCameras, RolloutAffectedCamera{
			CameraID:       p.CameraID,
			CameraName:     name,
			Mode:           p.Mode,
			CurrentVersion: matchedOld.Version,
			Compatible:     camCompat,
			Issues:         issues,
		})
	}

	respondOK(c, resp)
}

// RolloutVersion upgrades selected (or all compatible) camera pipelines and rules referencing older
// versions of the same operator to the specified active version, supporting canary rollout and param defaults.
func (h *OperatorsHandler) RolloutVersion(c *gin.Context) {
	verID, err := uuid.Parse(c.Param("version_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid version id", err))
		return
	}
	var req rolloutVersionRequest
	if bindErr := c.ShouldBindJSON(&req); bindErr != nil && !errors.Is(bindErr, io.EOF) {
		respondErr(c, domain.NewInvalidArgumentError("invalid rollout payload", bindErr))
		return
	}
	selectedCams := make(map[uuid.UUID]struct{}, len(req.CameraIDs))
	for _, raw := range req.CameraIDs {
		cid, pErr := uuid.Parse(raw)
		if pErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid camera_id "+raw, pErr))
			return
		}
		selectedCams[cid] = struct{}{}
	}

	ctx := c.Request.Context()
	targetVer, err := h.store.Queries().GetOperatorVersionByID(ctx, verID)
	if err != nil {
		respondErr(c, err)
		return
	}
	if targetVer.Status != "active" {
		respondErr(c, domain.NewInvalidArgumentError("only active operator versions can be rolled out", nil))
		return
	}
	siblings, err := h.store.Queries().ListOperatorVersionsByOperator(ctx, targetVer.OperatorID)
	if err != nil {
		respondErr(c, err)
		return
	}
	oldByID := make(map[uuid.UUID]sqlcgen.OperatorVersion, len(siblings))
	for _, s := range siblings {
		if s.ID != targetVer.ID {
			oldByID[s.ID] = s
		}
	}
	if len(oldByID) == 0 {
		respondOK(c, gin.H{
			"target_version_id":    targetVer.ID,
			"updated_cameras":      0,
			"updated_rules":        0,
			"skipped_incompatible": 0,
		})
		return
	}

	targetDefaults := make(map[string]any)
	if len(targetVer.DefaultParams) > 0 {
		_ = json.Unmarshal(targetVer.DefaultParams, &targetDefaults)
	}

	pipelines, err := h.store.Queries().ListAllCameraPipelines(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}

	updatedCameras := 0
	updatedRules := 0
	skippedIncompatible := 0
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		for _, p := range pipelines {
			if len(selectedCams) > 0 {
				if _, ok := selectedCams[p.CameraID]; !ok {
					continue
				}
			}
			var dag dagcompiler.DAGSpec
			if uErr := json.Unmarshal(p.DagSpec, &dag); uErr != nil {
				continue
			}
			var matchedOld *sqlcgen.OperatorVersion
			for _, n := range dag.Nodes {
				if ov, ok := oldByID[n.OperatorVersionID]; ok {
					ovCopy := ov
					matchedOld = &ovCopy
					break
				}
			}
			if matchedOld == nil {
				continue
			}

			camRules, rErr := q.ListRulesByCamera(ctx, p.CameraID)
			if rErr != nil {
				return rErr
			}
			if !req.Force {
				if issues := checkCameraUpgradeCompatibility(*matchedOld, targetVer, dag, camRules); len(issues) > 0 {
					skippedIncompatible++
					continue
				}
			}

			for i := range dag.Nodes {
				if _, isOld := oldByID[dag.Nodes[i].OperatorVersionID]; isOld {
					dag.Nodes[i].OperatorVersionID = targetVer.ID
					if dag.Nodes[i].Params == nil {
						dag.Nodes[i].Params = make(map[string]any)
					}
					// Fill newly added default params without overwriting existing camera-tuned params.
					for k, v := range targetDefaults {
						if _, exists := dag.Nodes[i].Params[k]; !exists {
							dag.Nodes[i].Params[k] = v
						}
					}
					// Apply explicit operator rollout overrides if provided.
					for k, v := range req.ParamOverrides {
						dag.Nodes[i].Params[k] = v
					}
				}
			}

			dagJSON, _ := json.Marshal(dag)
			reqOpIDs := dagcompiler.ExtractRequiredOperatorVersionIDs(dag)
			if _, upErr := q.UpsertCameraPipeline(ctx, sqlcgen.UpsertCameraPipelineParams{
				CameraID:                   p.CameraID,
				Mode:                       p.Mode,
				DagSpec:                    dagJSON,
				RequiredOperatorVersionIds: reqOpIDs,
				ScheduleMode:               p.ScheduleMode,
				PinnedNodeID:               p.PinnedNodeID,
				Enabled:                    p.Enabled,
			}); upErr != nil {
				return upErr
			}
			updatedCameras++

			for _, r := range camRules {
				if !r.OperatorVersionID.Valid {
					continue
				}
				if _, isOld := oldByID[r.OperatorVersionID.UUID]; !isOld {
					continue
				}
				if _, urErr := q.UpdateCameraRule(ctx, sqlcgen.UpdateCameraRuleParams{
					ID:                 r.ID,
					RoiID:              r.RoiID,
					BehaviorTemplateID: r.BehaviorTemplateID,
					PipelineNodeID:     r.PipelineNodeID,
					OperatorVersionID:  uuid.NullUUID{UUID: targetVer.ID, Valid: true},
					Name:               r.Name,
					RuleMode:           r.RuleMode,
					Params:             r.Params,
					NodeParamsOverride: r.NodeParamsOverride,
					ScheduleID:         r.ScheduleID,
					RecordVideo:        r.RecordVideo,
					VideoPreSeconds:    r.VideoPreSeconds,
					VideoPostSeconds:   r.VideoPostSeconds,
					Enabled:            r.Enabled,
				}); urErr != nil {
					return urErr
				}
				updatedRules++
			}
		}
		return nil
	}); err != nil {
		respondErr(c, err)
		return
	}

	if updatedCameras > 0 {
		emitConfigEvent(ctx, h.pub, h.log, "camera_pipeline", "rollout", targetVer.ID.String())
	}
	if updatedRules > 0 {
		emitConfigEvent(ctx, h.pub, h.log, "rule", "rollout", targetVer.ID.String())
	}
	recordAudit(c, h.store, h.log, "operator.rollout_version", "operator", targetVer.ID.String(),
		fmt.Sprintf("Rolled out operator version %s to %d camera(s) and %d rule(s)", targetVer.Version, updatedCameras, updatedRules),
		map[string]any{"updated_cameras": updatedCameras, "updated_rules": updatedRules, "skipped_incompatible": skippedIncompatible})
	respondOK(c, gin.H{
		"target_version_id":    targetVer.ID,
		"updated_cameras":      updatedCameras,
		"updated_rules":        updatedRules,
		"skipped_incompatible": skippedIncompatible,
	})
}

// SyncBehaviorTemplate recompiles all standard-mode camera pipelines referencing the given behavior template,
// preserving each camera's ROIs, schedules, alarm channels, and parameter overrides while applying updated
// template DAG blueprints, active operator versions, and output labels.
func (h *OperatorsHandler) SyncBehaviorTemplate(c *gin.Context) {
	tplID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid template id", err))
		return
	}
	ctx := c.Request.Context()
	tpl, err := h.store.Queries().GetBehaviorTemplateByID(ctx, tplID)
	if err != nil {
		respondErr(c, err)
		return
	}

	var tplLabels []string
	if len(tpl.OutputLabels) > 0 {
		_ = json.Unmarshal(tpl.OutputLabels, &tplLabels)
	}

	allRules, err := h.store.Queries().ListEnabledRules(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}
	affectedCamSet := make(map[uuid.UUID]struct{})
	for _, r := range allRules {
		if r.BehaviorTemplateID.Valid && r.BehaviorTemplateID.UUID == tplID {
			affectedCamSet[r.CameraID] = struct{}{}
		}
	}
	if len(affectedCamSet) == 0 {
		respondOK(c, gin.H{
			"template_id":             tplID,
			"synced_cameras":          0,
			"updated_rules":           0,
			"skipped_advanced_cameras": 0,
		})
		return
	}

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

	syncedCameras := 0
	updatedRules := 0
	skippedAdvanced := 0
	for camID := range affectedCamSet {
		existingPipe, pipeErr := h.store.Queries().GetCameraPipelineByCameraID(ctx, camID)
		if pipeErr == nil && existingPipe.Mode == "advanced" {
			skippedAdvanced++
			continue
		}
		if pipeErr != nil && !errors.Is(pipeErr, pgx.ErrNoRows) {
			respondErr(c, pipeErr)
			return
		}

		camRules, rErr := h.store.Queries().ListRulesByCamera(ctx, camID)
		if rErr != nil {
			respondErr(c, rErr)
			return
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
			continue
		}

		compiled, compErr := dagcompiler.CompileStandardPipeline(dagcompiler.StandardCompileInput{
			Rules:            bindings,
			Templates:        templates,
			ActiveOpsByKey:   activeByKey,
			DefaultTargetFPS: 5,
		})
		if compErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("compile standard camera pipeline: "+compErr.Error(), compErr))
			return
		}

		dagJSON, _ := json.Marshal(compiled.DAG)
		schedMode := "auto"
		var pinnedNode pgtype.Text
		if existingPipe.CameraID != uuid.Nil {
			schedMode = existingPipe.ScheduleMode
			pinnedNode = existingPipe.PinnedNodeID
		}

		if txErr := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
			if _, upErr := q.UpsertCameraPipeline(ctx, sqlcgen.UpsertCameraPipelineParams{
				CameraID:                   camID,
				Mode:                       "standard",
				DagSpec:                    dagJSON,
				RequiredOperatorVersionIds: compiled.RequiredOperatorVersionIDs,
				ScheduleMode:               schedMode,
				PinnedNodeID:               pinnedNode,
				Enabled:                    true,
			}); upErr != nil {
				return upErr
			}

			for _, r := range camRules {
				nodeID := compiled.RuleOutputNodeID[r.ID]
				opVerID := compiled.RuleOutputOpVersionID[r.ID]
				if nodeID == "" {
					continue
				}
				paramsBytes := r.Params
				// Refresh trigger labels for rules bound to this template when template declares output_labels.
				if r.BehaviorTemplateID.Valid && r.BehaviorTemplateID.UUID == tplID && len(tplLabels) > 0 {
					var paramMap map[string]any
					if json.Unmarshal(r.Params, &paramMap) == nil && paramMap != nil {
						paramMap["labels"] = tplLabels
						if encoded, mErr := json.Marshal(paramMap); mErr == nil {
							paramsBytes = encoded
						}
					}
				}
				if _, urErr := q.UpdateCameraRule(ctx, sqlcgen.UpdateCameraRuleParams{
					ID:                 r.ID,
					RoiID:              r.RoiID,
					BehaviorTemplateID: r.BehaviorTemplateID,
					PipelineNodeID:     nodeID,
					OperatorVersionID:  uuid.NullUUID{UUID: opVerID, Valid: opVerID != uuid.Nil},
					Name:               r.Name,
					RuleMode:           r.RuleMode,
					Params:             paramsBytes,
					NodeParamsOverride: r.NodeParamsOverride,
					ScheduleID:         r.ScheduleID,
					RecordVideo:        r.RecordVideo,
					VideoPreSeconds:    r.VideoPreSeconds,
					VideoPostSeconds:   r.VideoPostSeconds,
					Enabled:            r.Enabled,
				}); urErr != nil {
					return urErr
				}
				updatedRules++
			}
			return nil
		}); txErr != nil {
			respondErr(c, txErr)
			return
		}
		syncedCameras++
	}

	if syncedCameras > 0 {
		emitConfigEvent(ctx, h.pub, h.log, "camera_pipeline", "template_sync", tplID.String())
		emitConfigEvent(ctx, h.pub, h.log, "rule", "template_sync", tplID.String())
	}
	recordAudit(c, h.store, h.log, "behavior_template.sync", "behavior_template", tplID.String(),
		fmt.Sprintf("Synced template %s to %d camera(s) (%d rule(s), %d advanced skipped)", tpl.Name, syncedCameras, updatedRules, skippedAdvanced),
		map[string]any{"synced_cameras": syncedCameras, "updated_rules": updatedRules, "skipped_advanced_cameras": skippedAdvanced})
	respondOK(c, gin.H{
		"template_id":              tplID,
		"synced_cameras":           syncedCameras,
		"updated_rules":            updatedRules,
		"skipped_advanced_cameras": skippedAdvanced,
	})
}
