package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/oparchive"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

const (
	maxBatchUploadFileBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB per uploaded file/bundle
	maxBatchUploadedFiles         = 50
)

// OperatorUploadPreviewItem describes one discovered operator package in the pre-import checklist.
type OperatorUploadPreviewItem struct {
	PackageKey        string          `json:"package_key"`
	SourceFilename    string          `json:"source_filename"`
	OperatorKey       string          `json:"operator_key"`
	OperatorName      string          `json:"operator_name"`
	Version           string          `json:"version"`
	Role              string          `json:"role"`
	Category          string          `json:"category"`
	Arch              string          `json:"arch"`
	Accelerator       string          `json:"accelerator"`
	BaseVRAMMB        int             `json:"base_vram_mb"`
	PerStreamVRAMMB   int             `json:"per_stream_vram_mb"`
	SizeBytes         int64           `json:"size_bytes"`
	SHA256            string          `json:"sha256"`
	Status            string          `json:"status"` // new | exists_same | conflict_unused | conflict_in_use | invalid
	CanOverwrite      bool            `json:"can_overwrite"`
	ExistingVersionID string          `json:"existing_version_id,omitempty"`
	Reason            string          `json:"reason,omitempty"`
	ParamsSchema      json.RawMessage `json:"params_schema,omitempty"`
	DefaultParams     json.RawMessage `json:"default_params,omitempty"`
}

// OperatorUploadPreviewResponse is returned by POST /api/v1/operators/upload/preview.
type OperatorUploadPreviewResponse struct {
	Total               int                         `json:"total"`
	NewCount            int                         `json:"new_count"`
	ExistsSameCount     int                         `json:"exists_same_count"`
	ConflictUnusedCount int                         `json:"conflict_unused_count"`
	ConflictInUseCount  int                         `json:"conflict_in_use_count"`
	InvalidCount        int                         `json:"invalid_count"`
	Items               []OperatorUploadPreviewItem `json:"items"`
}

// OperatorBatchUploadResultItem describes the outcome of importing one operator package.
type OperatorBatchUploadResultItem struct {
	PackageKey     string                   `json:"package_key"`
	SourceFilename string                   `json:"source_filename"`
	OperatorKey    string                   `json:"operator_key"`
	OperatorName   string                   `json:"operator_name"`
	Version        string                   `json:"version"`
	Role           string                   `json:"role"`
	Arch           string                   `json:"arch"`
	Accelerator    string                   `json:"accelerator"`
	Action         string                   `json:"action"` // created | overwritten | skipped_same | failed
	Reason         string                   `json:"reason,omitempty"`
	Operator       *sqlcgen.Operator        `json:"operator,omitempty"`
	VersionRecord  *sqlcgen.OperatorVersion `json:"version_record,omitempty"`
}

// OperatorBatchUploadResponse is returned by POST /api/v1/operators/upload/batch.
type OperatorBatchUploadResponse struct {
	Total         int                             `json:"total"`
	ImportedCount int                             `json:"imported_count"`
	SkippedCount  int                             `json:"skipped_count"`
	FailedCount   int                             `json:"failed_count"`
	Items         []OperatorBatchUploadResultItem `json:"items"`
}

// PreviewUploadPackages inspects one or more uploaded single operator archives or multi-operator
// bundles without persisting anything, returning a confirmation checklist with conflict status.
func (h *OperatorsHandler) PreviewUploadPackages(c *gin.Context) {
	pkgs, cleanup, err := extractUploadedPackages(c)
	if err != nil {
		respondErr(c, err)
		return
	}
	defer cleanup()

	ctx := c.Request.Context()
	resp := OperatorUploadPreviewResponse{
		Total: len(pkgs),
		Items: make([]OperatorUploadPreviewItem, 0, len(pkgs)),
	}
	seenKeys := make(map[string]struct{}, len(pkgs))

	for _, pkg := range pkgs {
		item := OperatorUploadPreviewItem{
			PackageKey:     pkg.PackageKey(),
			SourceFilename: pkg.SourceFilename,
			SizeBytes:      pkg.SizeBytes,
			SHA256:         pkg.SHA256,
		}
		if pkg.Err != nil || pkg.Manifest == nil {
			item.Status = "invalid"
			if pkg.Err != nil {
				item.Reason = pkg.Err.Error()
			} else {
				item.Reason = "invalid operator package"
			}
			resp.InvalidCount++
			resp.Items = append(resp.Items, item)
			continue
		}

		m := pkg.Manifest
		item.OperatorKey = m.OperatorKey
		item.OperatorName = m.Name
		item.Version = m.Version
		item.Role = m.Role
		item.Category = m.Category
		item.Arch = m.Arch
		item.Accelerator = m.Accelerator
		item.BaseVRAMMB = m.Resources.BaseVRAMMB
		item.PerStreamVRAMMB = m.Resources.PerStreamVRAMMB
		if b, jErr := json.Marshal(m.ParamsSchema); jErr == nil && len(b) > 0 && string(b) != "null" {
			item.ParamsSchema = b
		}
		if b, jErr := json.Marshal(m.DefaultParams()); jErr == nil && len(b) > 0 && string(b) != "null" {
			item.DefaultParams = b
		}

		if _, dup := seenKeys[item.PackageKey]; dup {
			item.Status = "invalid"
			item.Reason = "duplicate operator version in the same upload batch"
			resp.InvalidCount++
			resp.Items = append(resp.Items, item)
			continue
		}
		seenKeys[item.PackageKey] = struct{}{}

		if h.store == nil {
			item.Status = "new"
			resp.NewCount++
			resp.Items = append(resp.Items, item)
			continue
		}

		existingVer, found, lookupErr := h.findExistingVersion(ctx, m)
		if lookupErr != nil {
			item.Status = "invalid"
			item.Reason = "lookup existing version failed: " + lookupErr.Error()
			resp.InvalidCount++
			resp.Items = append(resp.Items, item)
			continue
		}
		if !found {
			item.Status = "new"
			resp.NewCount++
			resp.Items = append(resp.Items, item)
			continue
		}

		item.ExistingVersionID = existingVer.ID.String()
		if existingVer.ArtifactSha256 == pkg.SHA256 {
			item.Status = "exists_same"
			item.Reason = "identical package (same SHA-256) already exists"
			resp.ExistsSameCount++
			resp.Items = append(resp.Items, item)
			continue
		}

		// Same version key, different content: check whether the existing version is in use.
		if inUseErr := h.checkVersionDeletable(ctx, existingVer.ID); inUseErr != nil {
			item.Status = "conflict_in_use"
			item.CanOverwrite = false
			item.Reason = inUseErr.Error()
			resp.ConflictInUseCount++
		} else {
			item.Status = "conflict_unused"
			item.CanOverwrite = true
			item.Reason = "same version already exists with different content (unused; can overwrite if enabled)"
			resp.ConflictUnusedCount++
		}
		resp.Items = append(resp.Items, item)
	}

	respondOK(c, resp)
}

// BatchUploadPackages imports one or more uploaded single operator archives or multi-operator bundles.
// Supports optional JSON array form field "selected_keys" to filter packages confirmed by the user,
// and boolean form field "overwrite_unused" to allow overwriting unused same-version artifacts.
func (h *OperatorsHandler) BatchUploadPackages(c *gin.Context) {
	if h.store == nil || h.storage == nil {
		respondErr(c, domain.NewInternalError("operator storage not configured", nil))
		return
	}

	pkgs, cleanup, err := extractUploadedPackages(c)
	if err != nil {
		respondErr(c, err)
		return
	}
	defer cleanup()

	var selectedSet map[string]struct{}
	if rawSelected := strings.TrimSpace(c.PostForm("selected_keys")); rawSelected != "" {
		var keys []string
		if jErr := json.Unmarshal([]byte(rawSelected), &keys); jErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid selected_keys JSON array", jErr))
			return
		}
		selectedSet = make(map[string]struct{}, len(keys))
		for _, k := range keys {
			selectedSet[strings.TrimSpace(k)] = struct{}{}
		}
	}

	overwriteUnused := strings.EqualFold(strings.TrimSpace(c.PostForm("overwrite_unused")), "true")
	statusVal := strings.TrimSpace(c.PostForm("status"))
	if !isValidVersionStatus(statusVal) {
		statusVal = "active"
	}

	ctx := c.Request.Context()
	resp := OperatorBatchUploadResponse{
		Items: make([]OperatorBatchUploadResultItem, 0, len(pkgs)),
	}
	seenKeys := make(map[string]struct{}, len(pkgs))

	for _, pkg := range pkgs {
		pkgKey := pkg.PackageKey()
		if selectedSet != nil {
			if _, ok := selectedSet[pkgKey]; !ok {
				continue
			}
		}

		resp.Total++
		resItem := OperatorBatchUploadResultItem{
			PackageKey:     pkgKey,
			SourceFilename: pkg.SourceFilename,
		}

		if pkg.Err != nil || pkg.Manifest == nil {
			resItem.Action = "failed"
			if pkg.Err != nil {
				resItem.Reason = pkg.Err.Error()
			} else {
				resItem.Reason = "invalid operator package"
			}
			resp.FailedCount++
			resp.Items = append(resp.Items, resItem)
			continue
		}

		m := pkg.Manifest
		resItem.OperatorKey = m.OperatorKey
		resItem.OperatorName = m.Name
		resItem.Version = m.Version
		resItem.Role = m.Role
		resItem.Arch = m.Arch
		resItem.Accelerator = m.Accelerator

		if _, dup := seenKeys[pkgKey]; dup {
			resItem.Action = "failed"
			resItem.Reason = "duplicate operator version in the same upload batch"
			resp.FailedCount++
			resp.Items = append(resp.Items, resItem)
			continue
		}
		seenKeys[pkgKey] = struct{}{}

		op, ver, action, reason, impErr := h.importSingleExtractedPackage(c, ctx, pkg, statusVal, overwriteUnused)
		if impErr != nil {
			resItem.Action = "failed"
			resItem.Reason = impErr.Error()
			resp.FailedCount++
		} else {
			resItem.Action = action
			resItem.Reason = reason
			if op != nil {
				opCopy := *op
				resItem.Operator = &opCopy
			}
			if ver != nil {
				verCopy := *ver
				resItem.VersionRecord = &verCopy
			}
			switch action {
			case "created", "overwritten":
				resp.ImportedCount++
			case "skipped_same":
				resp.SkippedCount++
			default:
				resp.FailedCount++
			}
		}
		resp.Items = append(resp.Items, resItem)
	}

	respondOK(c, resp)
}

func (h *OperatorsHandler) findExistingVersion(ctx context.Context, m *domain.OperatorManifest) (sqlcgen.OperatorVersion, bool, error) {
	existingOp, err := h.store.Queries().GetOperatorByKey(ctx, m.OperatorKey)
	if err != nil {
		// Operator does not exist yet -> version cannot exist.
		return sqlcgen.OperatorVersion{}, false, nil
	}
	existingVer, err := h.store.Queries().GetOperatorVersionByUniqueKey(ctx, sqlcgen.GetOperatorVersionByUniqueKeyParams{
		OperatorID:  existingOp.ID,
		Version:     m.Version,
		Arch:        m.Arch,
		Accelerator: m.Accelerator,
	})
	if err != nil {
		return sqlcgen.OperatorVersion{}, false, nil
	}
	return existingVer, true, nil
}

func (h *OperatorsHandler) importSingleExtractedPackage(
	c *gin.Context,
	ctx context.Context,
	pkg oparchive.ExtractedPackage,
	statusVal string,
	overwriteUnused bool,
) (*sqlcgen.Operator, *sqlcgen.OperatorVersion, string, string, error) {
	m := pkg.Manifest

	existingVer, found, err := h.findExistingVersion(ctx, m)
	if err != nil {
		return nil, nil, "", "", err
	}
	if found {
		if existingVer.ArtifactSha256 == pkg.SHA256 {
			existingOp, _ := h.store.Queries().GetOperatorByID(ctx, existingVer.OperatorID)
			return &existingOp, &existingVer, "skipped_same", "identical package already exists", nil
		}
		if !overwriteUnused {
			return nil, nil, "", "", fmt.Errorf("version %s@%s (%s/%s) already exists with different content; bump version or enable overwrite_unused",
				m.OperatorKey, m.Version, m.Arch, m.Accelerator)
		}
		if inUseErr := h.checkVersionDeletable(ctx, existingVer.ID); inUseErr != nil {
			return nil, nil, "", "", inUseErr
		}
	}

	archiveExt := "aegisop.tar.gz"
	contentType := "application/gzip"
	if pkg.Format == oparchive.FormatZip {
		archiveExt = "zip"
		contentType = "application/zip"
	}

	objectKey := fmt.Sprintf("operators/%s/%s/%s-%s/%s.%s",
		m.OperatorKey,
		m.Version,
		m.Arch,
		m.Accelerator,
		pkg.SHA256[:12],
		archiveExt,
	)

	f, err := os.Open(pkg.FilePath)
	if err != nil {
		return nil, nil, "", "", fmt.Errorf("open extracted package: %w", err)
	}
	putErr := h.storage.PutObject(ctx, objectKey, f, pkg.SizeBytes, contentType)
	_ = f.Close()
	if putErr != nil {
		return nil, nil, "", "", fmt.Errorf("upload operator archive to storage failed: %w", putErr)
	}

	labelsJSON, _ := json.Marshal(m.SupportedLabels())
	ioSpecJSON, _ := json.Marshal(m.IOSpec)
	depsJSON, _ := json.Marshal(m.DependsOn)
	if len(depsJSON) == 0 || string(depsJSON) == "null" {
		depsJSON = []byte(`[]`)
	}
	manifestJSON, _ := json.Marshal(m)
	paramsSchemaJSON, _ := json.Marshal(m.ParamsSchema)
	if len(paramsSchemaJSON) == 0 || string(paramsSchemaJSON) == "null" {
		paramsSchemaJSON = []byte(`[]`)
	}
	defaultParamsJSON, _ := json.Marshal(m.DefaultParams())

	var (
		parentOp   sqlcgen.Operator
		savedVer   sqlcgen.OperatorVersion
		action     = "created"
		oldObjKey  string
	)

	if err := h.store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		existingOp, opErr := q.GetOperatorByKey(ctx, m.OperatorKey)
		if opErr != nil {
			var createErr error
			existingOp, createErr = q.CreateOperator(ctx, sqlcgen.CreateOperatorParams{
				ID:              uuid.Must(uuid.NewV7()),
				OperatorKey:     m.OperatorKey,
				Name:            m.Name,
				Role:            m.Role,
				Category:        m.Category,
				Description:     m.Description,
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
				Name:            m.Name,
				Role:            m.Role,
				Category:        m.Category,
				Description:     m.Description,
				SupportedLabels: labelsJSON,
				IoSpec:          ioSpecJSON,
				DependsOn:       depsJSON,
			})
		}
		parentOp = existingOp

		if found {
			action = "overwritten"
			oldObjKey = existingVer.ArtifactObjectKey
			var updErr error
			savedVer, updErr = q.UpdateOperatorVersionArtifact(ctx, sqlcgen.UpdateOperatorVersionArtifactParams{
				ID:                existingVer.ID,
				RuntimeApiVersion: m.RuntimeAPIVersion,
				ArtifactObjectKey: objectKey,
				ArtifactSha256:    pkg.SHA256,
				ArtifactSizeBytes: pkg.SizeBytes,
				ManifestJson:      manifestJSON,
				ParamsSchema:      paramsSchemaJSON,
				DefaultParams:     defaultParamsJSON,
				BaseVramMb:        int32(m.Resources.BaseVRAMMB),      // #nosec G115 -- vram MB
				PerStreamVramMb:   int32(m.Resources.PerStreamVRAMMB), // #nosec G115 -- vram MB
				Status:            statusVal,
			})
			return updErr
		}

		var verErr error
		savedVer, verErr = q.CreateOperatorVersion(ctx, sqlcgen.CreateOperatorVersionParams{
			ID:                uuid.Must(uuid.NewV7()),
			OperatorID:        existingOp.ID,
			Version:           m.Version,
			Arch:              m.Arch,
			Accelerator:       m.Accelerator,
			RuntimeApiVersion: m.RuntimeAPIVersion,
			ArtifactObjectKey: objectKey,
			ArtifactSha256:    pkg.SHA256,
			ArtifactSizeBytes: pkg.SizeBytes,
			ManifestJson:      manifestJSON,
			ParamsSchema:      paramsSchemaJSON,
			DefaultParams:     defaultParamsJSON,
			BaseVramMb:        int32(m.Resources.BaseVRAMMB),      // #nosec G115 -- vram MB
			PerStreamVramMb:   int32(m.Resources.PerStreamVRAMMB), // #nosec G115 -- vram MB
			Status:            statusVal,
		})
		return verErr
	}); err != nil {
		_ = h.storage.DeleteObject(ctx, objectKey)
		return nil, nil, "", "", err
	}

	if oldObjKey != "" && oldObjKey != objectKey {
		_ = h.storage.DeleteObject(ctx, oldObjKey)
	}

	emitConfigEvent(ctx, h.pub, h.log, "operator_version", "uploaded", savedVer.ID.String())
	auditAction := "operator.upload_version"
	if action == "overwritten" {
		auditAction = "operator.overwrite_version"
	}
	recordAudit(c, h.store, h.log, auditAction, "operator", savedVer.ID.String(),
		fmt.Sprintf("%s %s@%s (%s/%s)", strings.ToUpper(action), m.OperatorKey, m.Version, m.Arch, m.Accelerator),
		map[string]any{"sha256": pkg.SHA256, "size_bytes": pkg.SizeBytes, "action": action})

	return &parentOp, &savedVer, action, "", nil
}

func extractUploadedPackages(c *gin.Context) ([]oparchive.ExtractedPackage, func(), error) {
	noop := func() {}
	form, err := c.MultipartForm()
	if err != nil {
		return nil, noop, domain.NewInvalidArgumentError("multipart form with 'files' or 'file' is required", err)
	}

	var headers []*multipart.FileHeader
	if fs := form.File["files"]; len(fs) > 0 {
		headers = append(headers, fs...)
	}
	if fs := form.File["file"]; len(fs) > 0 {
		headers = append(headers, fs...)
	}
	if len(headers) == 0 {
		return nil, noop, domain.NewInvalidArgumentError("at least one operator package file is required", nil)
	}
	if len(headers) > maxBatchUploadedFiles {
		return nil, noop, domain.NewInvalidArgumentError(fmt.Sprintf("too many files uploaded (max %d)", maxBatchUploadedFiles), nil)
	}

	tmpDir, err := os.MkdirTemp("", "aegis-opupload-*")
	if err != nil {
		return nil, noop, domain.NewInternalError("create upload temp dir failed", err)
	}
	var cleanups []func()
	cleanups = append(cleanups, func() { _ = os.RemoveAll(tmpDir) })
	cleanupAll := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}

	allPkgs := make([]oparchive.ExtractedPackage, 0, len(headers))
	for idx, fh := range headers {
		tmpFile, fErr := os.CreateTemp(tmpDir, fmt.Sprintf("upload_%03d_*", idx))
		if fErr != nil {
			cleanupAll()
			return nil, noop, domain.NewInternalError("create temp upload file failed", fErr)
		}
		tmpPath := tmpFile.Name()

		src, openErr := fh.Open()
		if openErr != nil {
			_ = tmpFile.Close()
			allPkgs = append(allPkgs, oparchive.ExtractedPackage{
				SourceFilename: fh.Filename,
				Err:            fmt.Errorf("open uploaded file: %w", openErr),
			})
			continue
		}
		written, copyErr := io.Copy(tmpFile, io.LimitReader(src, maxBatchUploadFileBytes+1))
		_ = src.Close()
		closeErr := tmpFile.Close()
		if copyErr != nil || closeErr != nil {
			allPkgs = append(allPkgs, oparchive.ExtractedPackage{
				SourceFilename: fh.Filename,
				Err:            fmt.Errorf("read uploaded file: %v", copyErr),
			})
			continue
		}
		if written > maxBatchUploadFileBytes {
			allPkgs = append(allPkgs, oparchive.ExtractedPackage{
				SourceFilename: fh.Filename,
				Err:            fmt.Errorf("uploaded archive exceeds 2GB limit"),
			})
			continue
		}

		pkgs, subCleanup, extErr := oparchive.ExtractPackages(tmpPath, fh.Filename, oparchive.DefaultMaxBundleBytes)
		cleanups = append(cleanups, subCleanup)
		if extErr != nil {
			allPkgs = append(allPkgs, oparchive.ExtractedPackage{
				SourceFilename: fh.Filename,
				Err:            extErr,
			})
			continue
		}
		allPkgs = append(allPkgs, pkgs...)
	}

	return allPkgs, cleanupAll, nil
}
