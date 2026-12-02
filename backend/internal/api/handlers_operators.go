package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/dagcompiler"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/oparchive"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
	"aegisvision/backend/internal/platform/storage"
)

// OperatorsHandler manages the Operator Registry, .aegisop.tar.gz uploads, signed artifact downloads,
// and user-facing behavior templates.
type OperatorsHandler struct {
	store   *postgres.Store
	storage storage.ObjectStorage
	signer  *auth.EvidenceSigner
	pub     EventPublisher
	log     *slog.Logger
}

// NewOperatorsHandler constructs an OperatorsHandler.
func NewOperatorsHandler(store *postgres.Store, obj storage.ObjectStorage, signer *auth.EvidenceSigner, pub EventPublisher, log *slog.Logger) *OperatorsHandler {
	return &OperatorsHandler{store: store, storage: obj, signer: signer, pub: pub, log: log}
}

type createOperatorRequest struct {
	OperatorKey     string          `json:"operator_key" binding:"required"`
	Name            string          `json:"name" binding:"required"`
	Role            string          `json:"role" binding:"required"`
	Category        string          `json:"category"`
	Description     string          `json:"description"`
	SupportedLabels []string        `json:"supported_labels"`
	IOSpec          json.RawMessage `json:"io_spec"`
	DependsOn       json.RawMessage `json:"depends_on"`
}

type updateOperatorRequest struct {
	Name            string          `json:"name" binding:"required"`
	Role            string          `json:"role" binding:"required"`
	Category        string          `json:"category"`
	Description     string          `json:"description"`
	SupportedLabels []string        `json:"supported_labels"`
	IOSpec          json.RawMessage `json:"io_spec"`
	DependsOn       json.RawMessage `json:"depends_on"`
}

type updateOperatorVersionRequest struct {
	Status        string          `json:"status" binding:"required"`
	DefaultParams json.RawMessage `json:"default_params"`
}

// OperatorVersionStats30d summarizes 30-day trigger and false-positive metrics per operator version.
type OperatorVersionStats30d struct {
	TotalAlarms        int64   `json:"total_alarms"`
	ConfirmedCount     int64   `json:"confirmed_count"`
	FalsePositiveCount int64   `json:"false_positive_count"`
	FalsePositiveRate  float64 `json:"false_positive_rate"`
}

// OperatorVersionWithStats enriches OperatorVersion with 30d quality stats and loaded node counts.
type OperatorVersionWithStats struct {
	sqlcgen.OperatorVersion
	Stats30d    OperatorVersionStats30d `json:"stats_30d"`
	LoadedNodes int64                   `json:"loaded_nodes"`
}

func isValidOperatorRole(role string) bool {
	return role == domain.OperatorRoleBaseAI || role == domain.OperatorRoleTaskAI || role == domain.OperatorRoleLogic
}

func isValidVersionStatus(s string) bool {
	return s == "draft" || s == "active" || s == "deprecated"
}

func defaultJSONObject(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

func defaultJSONArray(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`[]`)
	}
	return raw
}

// ListOperators returns registered operators (optionally filtered by ?role=base_ai|task_ai|logic).
func (h *OperatorsHandler) ListOperators(c *gin.Context) {
	var roleFilter pgtype.Text
	if r := strings.TrimSpace(c.Query("role")); r != "" {
		if !isValidOperatorRole(r) {
			respondErr(c, domain.NewInvalidArgumentError("role must be base_ai, task_ai, or logic", nil))
			return
		}
		roleFilter = pgtype.Text{String: r, Valid: true}
	}
	items, err := h.store.Queries().ListOperators(c.Request.Context(), roleFilter)
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, items)
}

// CreateOperator registers an operator catalog entry.
func (h *OperatorsHandler) CreateOperator(c *gin.Context) {
	var req createOperatorRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator payload", err))
		return
	}
	if !isValidOperatorRole(req.Role) {
		respondErr(c, domain.NewInvalidArgumentError("role must be base_ai, task_ai, or logic", nil))
		return
	}
	labelsJSON, _ := json.Marshal(req.SupportedLabels)
	if len(labelsJSON) == 0 || string(labelsJSON) == "null" {
		labelsJSON = []byte(`[]`)
	}
	ioSpec := req.IOSpec
	if len(ioSpec) == 0 {
		ioSpec = json.RawMessage(`{"inputs":[{"name":"frame","type":"image","required":true}],"outputs":[{"name":"detections","type":"detections"}]}`)
	}
	item, err := h.store.Queries().CreateOperator(c.Request.Context(), sqlcgen.CreateOperatorParams{
		ID:              uuid.Must(uuid.NewV7()),
		OperatorKey:     strings.TrimSpace(req.OperatorKey),
		Name:            strings.TrimSpace(req.Name),
		Role:            req.Role,
		Category:        strings.TrimSpace(req.Category),
		Description:     req.Description,
		SupportedLabels: labelsJSON,
		IoSpec:          ioSpec,
		DependsOn:       defaultJSONArray(req.DependsOn),
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	recordAudit(c, h.store, h.log, "operator.create", "operator", item.ID.String(), "Created operator "+item.Name, map[string]any{"operator_key": item.OperatorKey, "role": item.Role})
	respondCreated(c, item)
}

// UpdateOperator updates operator metadata.
func (h *OperatorsHandler) UpdateOperator(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator id", err))
		return
	}
	var req updateOperatorRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator payload", err))
		return
	}
	if !isValidOperatorRole(req.Role) {
		respondErr(c, domain.NewInvalidArgumentError("role must be base_ai, task_ai, or logic", nil))
		return
	}
	labelsJSON, _ := json.Marshal(req.SupportedLabels)
	if len(labelsJSON) == 0 || string(labelsJSON) == "null" {
		labelsJSON = []byte(`[]`)
	}
	item, err := h.store.Queries().UpdateOperator(c.Request.Context(), sqlcgen.UpdateOperatorParams{
		ID:              id,
		Name:            strings.TrimSpace(req.Name),
		Role:            req.Role,
		Category:        strings.TrimSpace(req.Category),
		Description:     req.Description,
		SupportedLabels: labelsJSON,
		IoSpec:          defaultJSONObject(req.IOSpec),
		DependsOn:       defaultJSONArray(req.DependsOn),
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	recordAudit(c, h.store, h.log, "operator.update", "operator", item.ID.String(), "Updated operator "+item.Name, nil)
	respondOK(c, item)
}

func (h *OperatorsHandler) checkVersionDeletable(ctx context.Context, verID uuid.UUID) error {
	cams, err := h.store.Queries().ListCamerasUsingOperatorVersion(ctx, []uuid.UUID{verID})
	if err != nil {
		return err
	}
	if len(cams) > 0 {
		names := make([]string, 0, len(cams))
		for _, cm := range cams {
			names = append(names, cm.CameraName)
		}
		return domain.NewConflictError(
			fmt.Sprintf("operator version is still used by camera pipelines: [%s]", strings.Join(names, ", ")),
			nil,
		)
	}
	deps, err := h.store.Queries().ListDeploymentsByOperatorVersion(ctx, verID)
	if err != nil {
		return err
	}
	activeNodes := make([]string, 0)
	for _, d := range deps {
		nodeReady := d.NodeStatus == domain.NodeStatusOnline && d.NodeRuntimeStatus == "ready"
		activelyLoaded := d.ActualState == domain.DeployStateLoaded ||
			d.ActualState == domain.DeployStateLoading ||
			d.ActualState == domain.DeployStateDownloading
		if nodeReady && activelyLoaded {
			activeNodes = append(activeNodes, d.NodeID)
		}
	}
	if len(activeNodes) > 0 {
		return domain.NewConflictError(
			fmt.Sprintf("operator version is still loaded on online nodes: [%s]; please unload it first", strings.Join(activeNodes, ", ")),
			nil,
		)
	}
	return nil
}

// DeleteOperator deletes an operator and its unused versions/unloaded deployment records.
func (h *OperatorsHandler) DeleteOperator(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator id", err))
		return
	}
	ctx := c.Request.Context()
	versions, err := h.store.Queries().ListOperatorVersionsByOperator(ctx, id)
	if err != nil {
		respondErr(c, err)
		return
	}
	for _, v := range versions {
		if cErr := h.checkVersionDeletable(ctx, v.ID); cErr != nil {
			respondErr(c, cErr)
			return
		}
	}
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		for _, v := range versions {
			if dErr := q.DeleteDeploymentsByOperatorVersion(ctx, v.ID); dErr != nil {
				return dErr
			}
			if dErr := q.DeleteOperatorVersion(ctx, v.ID); dErr != nil {
				return dErr
			}
		}
		return q.DeleteOperator(ctx, id)
	}); err != nil {
		respondErr(c, err)
		return
	}
	if h.storage != nil {
		for _, v := range versions {
			if v.ArtifactObjectKey != "" {
				_ = h.storage.DeleteObject(ctx, v.ArtifactObjectKey)
			}
		}
	}
	emitConfigEvent(ctx, h.pub, h.log, "operator", "deleted", id.String())
	recordAudit(c, h.store, h.log, "operator.delete", "operator", id.String(), "Deleted operator", nil)
	respondOK(c, gin.H{"deleted": true})
}

// DeleteVersion deletes a single operator version if no camera pipeline or active online node uses it.
func (h *OperatorsHandler) DeleteVersion(c *gin.Context) {
	verID, err := uuid.Parse(c.Param("version_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid version id", err))
		return
	}
	ctx := c.Request.Context()
	ver, err := h.store.Queries().GetOperatorVersionByID(ctx, verID)
	if err != nil {
		respondErr(c, err)
		return
	}
	if cErr := h.checkVersionDeletable(ctx, verID); cErr != nil {
		respondErr(c, cErr)
		return
	}
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if dErr := q.DeleteDeploymentsByOperatorVersion(ctx, verID); dErr != nil {
			return dErr
		}
		return q.DeleteOperatorVersion(ctx, verID)
	}); err != nil {
		respondErr(c, err)
		return
	}
	if h.storage != nil && ver.ArtifactObjectKey != "" {
		_ = h.storage.DeleteObject(ctx, ver.ArtifactObjectKey)
	}
	emitConfigEvent(ctx, h.pub, h.log, "operator_version", "deleted", verID.String())
	recordAudit(c, h.store, h.log, "operator.delete_version", "operator", verID.String(), "Deleted operator version "+ver.Version, nil)
	respondOK(c, gin.H{"deleted": true})
}

// RolloutVersion upgrades all camera pipelines and rules referencing older/other versions of the same
// operator to the specified active version in a single transaction, triggering zero-downtime hot reload.
func (h *OperatorsHandler) RolloutVersion(c *gin.Context) {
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
	if targetVer.Status != "active" {
		respondErr(c, domain.NewInvalidArgumentError("only active operator versions can be rolled out", nil))
		return
	}
	siblings, err := h.store.Queries().ListOperatorVersionsByOperator(ctx, targetVer.OperatorID)
	if err != nil {
		respondErr(c, err)
		return
	}
	oldVerSet := make(map[uuid.UUID]struct{}, len(siblings))
	for _, s := range siblings {
		if s.ID != targetVer.ID {
			oldVerSet[s.ID] = struct{}{}
		}
	}
	if len(oldVerSet) == 0 {
		respondOK(c, gin.H{
			"target_version_id": targetVer.ID,
			"updated_cameras":   0,
			"updated_rules":     0,
		})
		return
	}

	pipelines, err := h.store.Queries().ListAllCameraPipelines(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}

	updatedCameras := 0
	updatedRules := 0
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		for _, p := range pipelines {
			var dag dagcompiler.DAGSpec
			if uErr := json.Unmarshal(p.DagSpec, &dag); uErr != nil {
				continue
			}
			changed := false
			for i := range dag.Nodes {
				if _, isOld := oldVerSet[dag.Nodes[i].OperatorVersionID]; isOld {
					dag.Nodes[i].OperatorVersionID = targetVer.ID
					changed = true
				}
			}
			if !changed {
				continue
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

			camRules, rErr := q.ListRulesByCamera(ctx, p.CameraID)
			if rErr != nil {
				return rErr
			}
			for _, r := range camRules {
				if !r.OperatorVersionID.Valid {
					continue
				}
				if _, isOld := oldVerSet[r.OperatorVersionID.UUID]; !isOld {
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
		map[string]any{"updated_cameras": updatedCameras, "updated_rules": updatedRules})
	respondOK(c, gin.H{
		"target_version_id": targetVer.ID,
		"updated_cameras":   updatedCameras,
		"updated_rules":     updatedRules,
	})
}

// ListVersions returns all versions under an operator enriched with 30d FP stats and loaded node counts.
func (h *OperatorsHandler) ListVersions(c *gin.Context) {
	opID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator id", err))
		return
	}
	ctx := c.Request.Context()
	items, err := h.store.Queries().ListOperatorVersionsByOperator(ctx, opID)
	if err != nil {
		respondErr(c, err)
		return
	}
	statsByID := make(map[uuid.UUID]OperatorVersionStats30d)
	if rows, sErr := h.store.Queries().ListOperatorVersionStats30d(ctx, opID); sErr == nil {
		for _, r := range rows {
			statsByID[r.OperatorVersionID] = OperatorVersionStats30d{
				TotalAlarms:        r.TotalAlarms,
				ConfirmedCount:     r.ConfirmedCount,
				FalsePositiveCount: r.FalsePositiveCount,
				FalsePositiveRate:  safePercent(r.FalsePositiveCount, r.HandledCount),
			}
		}
	}
	loadedByVer := make(map[uuid.UUID]int64)
	if counts, cErr := h.store.Queries().CountLoadedNodesByOperatorVersion(ctx); cErr == nil {
		for _, r := range counts {
			loadedByVer[r.OperatorVersionID] = r.LoadedNodes
		}
	}

	out := make([]OperatorVersionWithStats, 0, len(items))
	for _, it := range items {
		out = append(out, OperatorVersionWithStats{
			OperatorVersion: it,
			Stats30d:        statsByID[it.ID],
			LoadedNodes:     loadedByVer[it.ID],
		})
	}
	respondOK(c, out)
}

// ListAllVersions returns all active/draft/deprecated operator versions with parent operator metadata.
func (h *OperatorsHandler) ListAllVersions(c *gin.Context) {
	ctx := c.Request.Context()
	ops, err := h.store.Queries().ListOperators(ctx, pgtype.Text{})
	if err != nil {
		respondErr(c, err)
		return
	}
	opByID := make(map[uuid.UUID]sqlcgen.Operator, len(ops))
	for _, o := range ops {
		opByID[o.ID] = o
	}
	vers, err := h.store.Queries().ListAllOperatorVersions(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}
	type enrichedVersion struct {
		sqlcgen.OperatorVersion
		OperatorKey     string          `json:"operator_key"`
		OperatorName    string          `json:"operator_name"`
		Role            string          `json:"role"`
		SupportedLabels json.RawMessage `json:"supported_labels"`
		IOSpec          json.RawMessage `json:"io_spec"`
		DependsOn       json.RawMessage `json:"depends_on"`
	}
	out := make([]enrichedVersion, 0, len(vers))
	for _, v := range vers {
		parent := opByID[v.OperatorID]
		out = append(out, enrichedVersion{
			OperatorVersion: v,
			OperatorKey:     parent.OperatorKey,
			OperatorName:    parent.Name,
			Role:            parent.Role,
			SupportedLabels: parent.SupportedLabels,
			IOSpec:          parent.IoSpec,
			DependsOn:       parent.DependsOn,
		})
	}
	respondOK(c, out)
}

// UploadPackage accepts a multipart .aegisop.tar.gz upload, validates manifest & tar safety,
// stores the archive in ObjectStorage, auto-creates/updates the parent operator, and registers the version.
func (h *OperatorsHandler) UploadPackage(c *gin.Context) {
	fileHeader, err := c.FormFile("file")
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("multipart field 'file' (.aegisop.tar.gz or .zip) is required", err))
		return
	}
	f, err := fileHeader.Open()
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("failed to open uploaded file", err))
		return
	}
	defer func() { _ = f.Close() }()

	rawBytes, err := io.ReadAll(io.LimitReader(f, 512*1024*1024+1))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("failed to read uploaded file", err))
		return
	}
	if int64(len(rawBytes)) > 512*1024*1024 {
		respondErr(c, domain.NewInvalidArgumentError("operator archive exceeds 512MB upload limit", nil))
		return
	}

	manifest, sha256Hex, archiveSize, err := oparchive.ValidateOperatorArchive(bytes.NewReader(rawBytes), oparchive.DefaultMaxExtractBytes)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator archive: "+err.Error(), err))
		return
	}

	if h.store == nil || h.storage == nil {
		respondErr(c, domain.NewInternalError("operator storage not configured", nil))
		return
	}

	archiveExt := "aegisop.tar.gz"
	contentType := "application/gzip"
	if format, fErr := oparchive.DetectFormat(rawBytes); fErr == nil && format == oparchive.FormatZip {
		archiveExt = "zip"
		contentType = "application/zip"
	}

	objectKey := fmt.Sprintf("operators/%s/%s/%s-%s/%s.%s",
		manifest.OperatorKey,
		manifest.Version,
		manifest.Arch,
		manifest.Accelerator,
		sha256Hex[:12],
		archiveExt,
	)
	ctx := c.Request.Context()
	if err := h.storage.PutObject(ctx, objectKey, bytes.NewReader(rawBytes), archiveSize, contentType); err != nil {
		respondErr(c, domain.NewInternalError("upload operator archive to storage failed", err))
		return
	}

	labelsJSON, _ := json.Marshal(manifest.SupportedLabels())
	ioSpecJSON, _ := json.Marshal(manifest.IOSpec)
	depsJSON, _ := json.Marshal(manifest.DependsOn)
	if len(depsJSON) == 0 || string(depsJSON) == "null" {
		depsJSON = []byte(`[]`)
	}
	manifestJSON, _ := json.Marshal(manifest)
	paramsSchemaJSON, _ := json.Marshal(manifest.ParamsSchema)
	if len(paramsSchemaJSON) == 0 || string(paramsSchemaJSON) == "null" {
		paramsSchemaJSON = []byte(`[]`)
	}
	defaultParamsJSON, _ := json.Marshal(manifest.DefaultParams())

	var createdVer sqlcgen.OperatorVersion
	var parentOp sqlcgen.Operator
	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		existingOp, opErr := q.GetOperatorByKey(ctx, manifest.OperatorKey)
		if opErr != nil {
			var createErr error
			existingOp, createErr = q.CreateOperator(ctx, sqlcgen.CreateOperatorParams{
				ID:              uuid.Must(uuid.NewV7()),
				OperatorKey:     manifest.OperatorKey,
				Name:            manifest.Name,
				Role:            manifest.Role,
				Category:        manifest.Category,
				Description:     manifest.Description,
				SupportedLabels: labelsJSON,
				IoSpec:          ioSpecJSON,
				DependsOn:       depsJSON,
			})
			if createErr != nil {
				return createErr
			}
		} else {
			existingOp, _ = q.UpdateOperator(ctx, sqlcgen.UpdateOperatorParams{
				ID:              existingOp.ID,
				Name:            manifest.Name,
				Role:            manifest.Role,
				Category:        manifest.Category,
				Description:     manifest.Description,
				SupportedLabels: labelsJSON,
				IoSpec:          ioSpecJSON,
				DependsOn:       depsJSON,
			})
		}
		parentOp = existingOp

		statusVal := strings.TrimSpace(c.PostForm("status"))
		if !isValidVersionStatus(statusVal) {
			statusVal = "active"
		}

		var verErr error
		createdVer, verErr = q.CreateOperatorVersion(ctx, sqlcgen.CreateOperatorVersionParams{
			ID:                uuid.Must(uuid.NewV7()),
			OperatorID:        existingOp.ID,
			Version:           manifest.Version,
			Arch:              manifest.Arch,
			Accelerator:       manifest.Accelerator,
			RuntimeApiVersion: manifest.RuntimeAPIVersion,
			ArtifactObjectKey: objectKey,
			ArtifactSha256:    sha256Hex,
			ArtifactSizeBytes: archiveSize,
			ManifestJson:      manifestJSON,
			ParamsSchema:      paramsSchemaJSON,
			DefaultParams:     defaultParamsJSON,
			BaseVramMb:        int32(manifest.Resources.BaseVRAMMB),      // #nosec G115 -- vram MB
			PerStreamVramMb:   int32(manifest.Resources.PerStreamVRAMMB), // #nosec G115 -- vram MB
			Status:            statusVal,
		})
		return verErr
	}); err != nil {
		_ = h.storage.DeleteObject(ctx, objectKey)
		respondErr(c, err)
		return
	}

	emitConfigEvent(ctx, h.pub, h.log, "operator_version", "uploaded", createdVer.ID.String())
	recordAudit(c, h.store, h.log, "operator.upload_version", "operator", createdVer.ID.String(),
		fmt.Sprintf("Uploaded %s@%s (%s/%s)", manifest.OperatorKey, manifest.Version, manifest.Arch, manifest.Accelerator),
		map[string]any{"sha256": sha256Hex, "size_bytes": archiveSize})

	respondCreated(c, gin.H{
		"operator": parentOp,
		"version":  createdVer,
		"manifest": manifest,
	})
}

// ServeArtifact streams an operator .aegisop.tar.gz package to aegis-agent after verifying HMAC signature.
func (h *OperatorsHandler) ServeArtifact(c *gin.Context) {
	verIDStr := c.Param("version_id")
	verID, err := uuid.Parse(verIDStr)
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator version id", err))
		return
	}
	if h.signer == nil || !h.signer.VerifyOperatorArtifactSignature(verIDStr, c.Query("exp"), c.Query("sig"), time.Now().UTC()) {
		respondErr(c, domain.NewUnauthorizedError("invalid or expired artifact download signature", nil))
		return
	}
	ver, err := h.store.Queries().GetOperatorVersionByID(c.Request.Context(), verID)
	if err != nil {
		respondErr(c, err)
		return
	}
	if h.storage == nil {
		respondErr(c, domain.NewInternalError("object storage not configured", nil))
		return
	}
	rc, meta, err := h.storage.GetObject(c.Request.Context(), ver.ArtifactObjectKey, "")
	if err != nil {
		respondErr(c, domain.NewNotFoundError("operator artifact not found", err))
		return
	}
	defer func() { _ = rc.Close() }()
	artifactCT := "application/gzip"
	if strings.HasSuffix(strings.ToLower(ver.ArtifactObjectKey), ".zip") {
		artifactCT = "application/zip"
	}
	c.DataFromReader(http.StatusOK, meta.ContentLength, artifactCT, rc, map[string]string{
		"X-Content-SHA256": ver.ArtifactSha256,
	})
}

// UpdateVersion updates status and default parameters of an operator version.
func (h *OperatorsHandler) UpdateVersion(c *gin.Context) {
	verID, err := uuid.Parse(c.Param("version_id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid version id", err))
		return
	}
	var req updateOperatorVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator version payload", err))
		return
	}
	if !isValidVersionStatus(req.Status) {
		respondErr(c, domain.NewInvalidArgumentError("status must be draft, active, or deprecated", nil))
		return
	}
	ver, err := h.store.Queries().UpdateOperatorVersion(c.Request.Context(), sqlcgen.UpdateOperatorVersionParams{
		ID:            verID,
		Status:        req.Status,
		DefaultParams: defaultJSONObject(req.DefaultParams),
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(c.Request.Context(), h.pub, h.log, "operator_version", "updated", ver.ID.String())
	recordAudit(c, h.store, h.log, "operator.update_version", "operator", ver.ID.String(), "Updated operator version status to "+ver.Status, nil)
	respondOK(c, ver)
}

type behaviorTemplateRequest struct {
	TemplateKey     string          `json:"template_key"`
	Name            string          `json:"name" binding:"required"`
	Description     string          `json:"description"`
	Icon            string          `json:"icon"`
	DAGBlueprint    json.RawMessage `json:"dag_blueprint" binding:"required"`
	ExposedParams   json.RawMessage `json:"exposed_params"`
	DefaultRuleMode string          `json:"default_rule_mode"`
	OutputLabels    json.RawMessage `json:"output_labels"`
	Enabled         *bool           `json:"enabled"`
}

// ListBehaviorTemplates returns all behavior templates.
func (h *OperatorsHandler) ListBehaviorTemplates(c *gin.Context) {
	items, err := h.store.Queries().ListBehaviorTemplates(c.Request.Context())
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, items)
}

// CreateBehaviorTemplate creates a reusable standard-mode behavior template.
func (h *OperatorsHandler) CreateBehaviorTemplate(c *gin.Context) {
	var req behaviorTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid behavior template payload", err))
		return
	}
	if strings.TrimSpace(req.TemplateKey) == "" {
		respondErr(c, domain.NewInvalidArgumentError("template_key is required", nil))
		return
	}
	mode := req.DefaultRuleMode
	if mode == "" {
		mode = domain.RuleModeAnomalyDetect
	}
	icon := req.Icon
	if icon == "" {
		icon = "shield"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	item, err := h.store.Queries().CreateBehaviorTemplate(c.Request.Context(), sqlcgen.CreateBehaviorTemplateParams{
		ID:              uuid.Must(uuid.NewV7()),
		TemplateKey:     strings.TrimSpace(req.TemplateKey),
		Name:            strings.TrimSpace(req.Name),
		Description:     req.Description,
		Icon:            icon,
		DagBlueprint:    defaultJSONObject(req.DAGBlueprint),
		ExposedParams:   defaultJSONArray(req.ExposedParams),
		DefaultRuleMode: mode,
		OutputLabels:    defaultJSONArray(req.OutputLabels),
		Enabled:         enabled,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	respondCreated(c, item)
}

// UpdateBehaviorTemplate updates an existing behavior template.
func (h *OperatorsHandler) UpdateBehaviorTemplate(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid template id", err))
		return
	}
	var req behaviorTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid behavior template payload", err))
		return
	}
	mode := req.DefaultRuleMode
	if mode == "" {
		mode = domain.RuleModeAnomalyDetect
	}
	icon := req.Icon
	if icon == "" {
		icon = "shield"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	item, err := h.store.Queries().UpdateBehaviorTemplate(c.Request.Context(), sqlcgen.UpdateBehaviorTemplateParams{
		ID:              id,
		Name:            strings.TrimSpace(req.Name),
		Description:     req.Description,
		Icon:            icon,
		DagBlueprint:    defaultJSONObject(req.DAGBlueprint),
		ExposedParams:   defaultJSONArray(req.ExposedParams),
		DefaultRuleMode: mode,
		OutputLabels:    defaultJSONArray(req.OutputLabels),
		Enabled:         enabled,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, item)
}

// DeleteBehaviorTemplate deletes a behavior template.
func (h *OperatorsHandler) DeleteBehaviorTemplate(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid template id", err))
		return
	}
	if err := h.store.Queries().DeleteBehaviorTemplate(c.Request.Context(), id); err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, gin.H{"deleted": true})
}
