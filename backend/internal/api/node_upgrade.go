package api

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/storage"
)

const (
	redisHashNodeBundles   = "aegis:node_upgrade:bundles"
	redisHashNodeJobs      = "aegis:node_upgrade:jobs"
	nodeBundleObjPrefix    = "node-bundles/"
	nodeUpgradeMaxUpload   = 4 << 30 // 4 GiB
	nodeUpgradeStepTimeout = 6 * time.Minute
)

var (
	nodeBundleFilenameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$`)
	nodeVersionRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
)

// NodeBundleManifest matches the manifest.json emitted by deploy/scripts/pack-agent.sh.
type NodeBundleManifest struct {
	BundleType string `json:"bundle_type"`
	Version    string `json:"version"`
	Variant    string `json:"variant"`
	GitCommit  string `json:"git_commit,omitempty"`
	BuildTime  string `json:"build_time,omitempty"`
}

// NodeBundleInfo describes an uploaded compute-node offline upgrade archive.
type NodeBundleInfo struct {
	Filename   string    `json:"filename"`
	Version    string    `json:"version"`
	Variant    string    `json:"variant"`
	GitCommit  string    `json:"git_commit,omitempty"`
	BuildTime  string    `json:"build_time,omitempty"`
	SizeBytes  int64     `json:"size_bytes"`
	SHA256     string    `json:"sha256"`
	ObjectKey  string    `json:"object_key"`
	UploadedAt time.Time `json:"uploaded_at"`
}

// NodeUpgradeTarget tracks the rollout state of a single compute node within a batch job.
type NodeUpgradeTarget struct {
	NodeID         string     `json:"node_id"`
	Hostname       string     `json:"hostname"`
	IPAddr         string     `json:"ip_addr"`
	FromVersion    string     `json:"from_version"`
	CurrentVersion string     `json:"current_version"`
	RuntimeVersion string     `json:"runtime_version"`
	CommandID      string     `json:"command_id,omitempty"`
	Status         string     `json:"status"` // pending, dispatching, applying, succeeded, failed
	Message        string     `json:"message,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// NodeUpgradeBatchJob tracks a batch upgrade across one or more compute nodes.
type NodeUpgradeBatchJob struct {
	ID             string              `json:"id"`
	BundleFilename string              `json:"bundle_filename"`
	TargetVersion  string              `json:"target_version"`
	Variant        string              `json:"variant"`
	Strategy       string              `json:"strategy"` // serial or parallel
	Status         string              `json:"status"`   // running, succeeded, partial_failed, failed
	CreatedBy      string              `json:"created_by,omitempty"`
	StartedAt      time.Time           `json:"started_at"`
	FinishedAt     *time.Time          `json:"finished_at,omitempty"`
	Targets        []NodeUpgradeTarget `json:"targets"`
}

type nodeUpgradeKV interface {
	GetAgentRoute(ctx context.Context, nodeID string) (string, error)
	GetJSON(ctx context.Context, key string, dest any) error
	HSetJSON(ctx context.Context, hashKey, field string, val any) error
	HGetAllRaw(ctx context.Context, hashKey string) (map[string]string, error)
	HDel(ctx context.Context, hashKey string, fields ...string) error
}

type agentCommandPublisher interface {
	PublishAgentCommand(ctx context.Context, ingestInstanceID string, body []byte) error
}

// NodeUpgradeHandler manages compute-node offline bundles and batch remote upgrades.
type NodeUpgradeHandler struct {
	store         *postgres.Store
	cache         CacheStore
	pub           EventPublisher
	storage       storage.ObjectStorage
	signer        *auth.EvidenceSigner
	publicBaseURL string
	logger        *slog.Logger

	mu         sync.RWMutex
	memBundles map[string]NodeBundleInfo
	memJobs    map[string]*NodeUpgradeBatchJob
}

// NewNodeUpgradeHandler constructs a NodeUpgradeHandler.
func NewNodeUpgradeHandler(
	store *postgres.Store,
	cache CacheStore,
	pub EventPublisher,
	objStore storage.ObjectStorage,
	signer *auth.EvidenceSigner,
	publicBaseURL string,
	log *slog.Logger,
) *NodeUpgradeHandler {
	if log == nil {
		log = slog.Default()
	}
	return &NodeUpgradeHandler{
		store:         store,
		cache:         cache,
		pub:           pub,
		storage:       objStore,
		signer:        signer,
		publicBaseURL: strings.TrimRight(strings.TrimSpace(publicBaseURL), "/"),
		logger:        log,
		memBundles:    make(map[string]NodeBundleInfo),
		memJobs:       make(map[string]*NodeUpgradeBatchJob),
	}
}

func (h *NodeUpgradeHandler) kv() nodeUpgradeKV {
	if kv, ok := h.cache.(nodeUpgradeKV); ok {
		return kv
	}
	return nil
}

// ListBundles returns all uploaded compute-node offline bundles sorted newest first.
func (h *NodeUpgradeHandler) ListBundles(c *gin.Context) {
	items := h.loadBundles(c.Request.Context())
	respondOK(c, items)
}

// UploadBundle streams and validates a compute-node offline bundle, then persists it to object storage.
func (h *NodeUpgradeHandler) UploadBundle(c *gin.Context) {
	if h.storage == nil {
		respondErr(c, updaterUnavailableErr("object storage is not configured", http.StatusServiceUnavailable))
		return
	}

	mr, err := c.Request.MultipartReader()
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("expected multipart/form-data upload", err))
		return
	}

	for {
		part, err := mr.NextPart()
		if err != nil {
			respondErr(c, domain.NewInvalidArgumentError("missing file field in upload", err))
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}

		rawName := strings.TrimSpace(part.FileName())
		cleanName := filepath.Base(rawName)
		if cleanName != rawName || !nodeBundleFilenameRe.MatchString(cleanName) {
			_ = part.Close()
			respondErr(c, domain.NewInvalidArgumentError("invalid compute-node bundle filename (must end with .tar.gz)", nil))
			return
		}

		tmpFile, err := os.CreateTemp("", "aegis-node-bundle-*.tar.gz")
		if err != nil {
			_ = part.Close()
			respondErr(c, domain.NewInternalError("failed to create temp file", err))
			return
		}
		tmpPath := tmpFile.Name()
		defer func() { _ = os.Remove(tmpPath) }()

		hasher := sha256.New()
		written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(part, nodeUpgradeMaxUpload+1))
		_ = part.Close()
		_ = tmpFile.Close()
		if copyErr != nil {
			respondErr(c, domain.NewInternalError("failed to read uploaded bundle", copyErr))
			return
		}
		if written > nodeUpgradeMaxUpload {
			respondErr(c, domain.NewInvalidArgumentError("bundle exceeds maximum allowed size", nil))
			return
		}

		manifest, mErr := extractNodeBundleManifest(tmpPath)
		if mErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid compute-node bundle: "+mErr.Error(), mErr))
			return
		}

		objKey := nodeBundleObjPrefix + cleanName
		f, err := os.Open(tmpPath)
		if err != nil {
			respondErr(c, domain.NewInternalError("reopen temp bundle failed", err))
			return
		}
		putErr := h.storage.PutObject(c.Request.Context(), objKey, f, written, "application/gzip")
		_ = f.Close()
		if putErr != nil {
			h.logger.Error("store compute-node bundle failed", "object_key", objKey, "err", putErr)
			respondErr(c, domain.NewInternalError("failed to store compute-node bundle", putErr))
			return
		}

		info := NodeBundleInfo{
			Filename:   cleanName,
			Version:    manifest.Version,
			Variant:    manifest.Variant,
			GitCommit:  manifest.GitCommit,
			BuildTime:  manifest.BuildTime,
			SizeBytes:  written,
			SHA256:     hex.EncodeToString(hasher.Sum(nil)),
			ObjectKey:  objKey,
			UploadedAt: time.Now().UTC(),
		}
		if err := h.saveBundleMeta(c.Request.Context(), info); err != nil {
			h.logger.Warn("persist compute-node bundle metadata failed", "err", err)
		}
		respondCreated(c, info)
		return
	}
}

// DeleteBundle removes an uploaded compute-node bundle from storage and metadata.
func (h *NodeUpgradeHandler) DeleteBundle(c *gin.Context) {
	filename := strings.TrimSpace(c.Param("filename"))
	if filepath.Base(filename) != filename || !nodeBundleFilenameRe.MatchString(filename) {
		respondErr(c, domain.NewInvalidArgumentError("invalid bundle filename", nil))
		return
	}
	if h.storage != nil {
		_ = h.storage.DeleteObject(c.Request.Context(), nodeBundleObjPrefix+filename)
	}
	h.deleteBundleMeta(c.Request.Context(), filename)
	respondOK(c, gin.H{"deleted": filename})
}

// DownloadBundle serves an uploaded compute-node bundle over an HMAC-signed URL for aegis-agent.
func (h *NodeUpgradeHandler) DownloadBundle(c *gin.Context) {
	if h.storage == nil || h.signer == nil {
		respondErr(c, updaterUnavailableErr("bundle download is unavailable", http.StatusServiceUnavailable))
		return
	}
	filename := strings.TrimSpace(c.Param("filename"))
	exp := c.Query("exp")
	sig := c.Query("sig")
	if !h.signer.VerifyEvidenceSignature(filename, "node_bundle", exp, sig, time.Now().UTC()) {
		respondErr(c, domain.NewUnauthorizedError("invalid or expired download signature", nil))
		return
	}
	rc, meta, err := h.storage.GetObject(c.Request.Context(), nodeBundleObjPrefix+filename, "")
	if err != nil {
		respondErr(c, domain.NewNotFoundError("compute-node bundle not found", err))
		return
	}
	defer func() { _ = rc.Close() }()
	contentType := meta.ContentType
	if contentType == "" {
		contentType = "application/gzip"
	}
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	c.DataFromReader(http.StatusOK, meta.ContentLength, contentType, rc, nil)
}

// ListJobs returns recent compute-node batch upgrade jobs sorted newest first.
func (h *NodeUpgradeHandler) ListJobs(c *gin.Context) {
	jobs := h.loadJobs(c.Request.Context())
	respondOK(c, jobs)
}

type startNodeUpgradeRequest struct {
	BundleFilename string   `json:"bundle_filename"`
	NodeIDs        []string `json:"node_ids"`
	Strategy       string   `json:"strategy"`
}

// StartBatchJob initiates a serial or parallel compute-node upgrade across selected nodes.
func (h *NodeUpgradeHandler) StartBatchJob(c *gin.Context) {
	var req startNodeUpgradeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid request payload", err))
		return
	}
	req.BundleFilename = strings.TrimSpace(req.BundleFilename)
	if req.BundleFilename == "" || len(req.NodeIDs) == 0 {
		respondErr(c, domain.NewInvalidArgumentError("bundle_filename and node_ids are required", nil))
		return
	}
	strategy := strings.ToLower(strings.TrimSpace(req.Strategy))
	if strategy != "parallel" {
		strategy = "serial"
	}

	bundle, ok := h.findBundle(c.Request.Context(), req.BundleFilename)
	if !ok {
		respondErr(c, domain.NewNotFoundError("compute-node bundle not found", nil))
		return
	}

	targets := make([]NodeUpgradeTarget, 0, len(req.NodeIDs))
	seen := make(map[string]struct{}, len(req.NodeIDs))
	nodeRows := h.loadNodeIndex(c.Request.Context())
	for _, rawID := range req.NodeIDs {
		nid := strings.TrimSpace(rawID)
		if nid == "" {
			continue
		}
		if _, dup := seen[nid]; dup {
			continue
		}
		seen[nid] = struct{}{}
		t := NodeUpgradeTarget{
			NodeID: nid,
			Status: "pending",
		}
		if info, exists := nodeRows[nid]; exists {
			t.Hostname = info.hostname
			t.IPAddr = info.ipAddr
			t.FromVersion = info.agentVersion
			t.CurrentVersion = info.agentVersion
			t.RuntimeVersion = info.runtimeVersion
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		respondErr(c, domain.NewInvalidArgumentError("at least one valid node_id is required", nil))
		return
	}

	createdBy := ""
	if claims, ok := auth.CurrentClaims(c); ok && claims != nil {
		createdBy = claims.Username
	}

	job := &NodeUpgradeBatchJob{
		ID:             uuid.Must(uuid.NewV7()).String(),
		BundleFilename: bundle.Filename,
		TargetVersion:  bundle.Version,
		Variant:        bundle.Variant,
		Strategy:       strategy,
		Status:         "running",
		CreatedBy:      createdBy,
		StartedAt:      time.Now().UTC(),
		Targets:        targets,
	}
	h.saveJob(c.Request.Context(), job)

	go h.runBatchJob(job.ID, bundle)

	c.JSON(http.StatusAccepted, Envelope{
		Code:    domain.CodeOK,
		Message: "ok",
		Data:    job,
	})
}

func (h *NodeUpgradeHandler) runBatchJob(jobID string, bundle NodeBundleInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	job := h.getJob(ctx, jobID)
	if job == nil {
		return
	}

	if job.Strategy == "parallel" {
		var wg sync.WaitGroup
		for idx := range job.Targets {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				h.upgradeSingleTarget(ctx, jobID, i, bundle)
			}(idx)
		}
		wg.Wait()
	} else {
		for idx := range job.Targets {
			h.upgradeSingleTarget(ctx, jobID, idx, bundle)
		}
	}

	h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
		now := time.Now().UTC()
		j.FinishedAt = &now
		succeeded, failed := 0, 0
		for _, t := range j.Targets {
			if t.Status == "succeeded" {
				succeeded++
			} else {
				failed++
			}
		}
		switch {
		case failed == 0:
			j.Status = "succeeded"
		case succeeded == 0:
			j.Status = "failed"
		default:
			j.Status = "partial_failed"
		}
	})
}

func (h *NodeUpgradeHandler) upgradeSingleTarget(ctx context.Context, jobID string, idx int, bundle NodeBundleInfo) {
	var nodeID string
	cmdID := uuid.Must(uuid.NewV7()).String()
	now := time.Now().UTC()
	h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
		if idx < len(j.Targets) {
			nodeID = j.Targets[idx].NodeID
			j.Targets[idx].CommandID = cmdID
			j.Targets[idx].Status = "dispatching"
			j.Targets[idx].StartedAt = &now
			j.Targets[idx].Message = "dispatching upgrade command to compute node"
		}
	})
	if nodeID == "" {
		return
	}

	failTarget := func(msg string) {
		fin := time.Now().UTC()
		h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
			if idx < len(j.Targets) {
				j.Targets[idx].Status = "failed"
				j.Targets[idx].Message = msg
				j.Targets[idx].FinishedAt = &fin
			}
		})
	}

	kv := h.kv()
	cmdPub, pubOK := h.pub.(agentCommandPublisher)
	if kv == nil || !pubOK || h.signer == nil {
		failTarget("control plane messaging or signer not configured")
		return
	}

	ingestInst, err := kv.GetAgentRoute(ctx, nodeID)
	if err != nil || strings.TrimSpace(ingestInst) == "" {
		failTarget("compute node is offline or has no active ingest route")
		return
	}

	downloadURL := h.signBundleDownloadURL(bundle.Filename, 30*time.Minute)
	envelope := map[string]any{
		"command_id":   cmdID,
		"node_id":      nodeID,
		"command_type": "upgrade_node",
		"upgrade_node": map[string]any{
			"job_id":         jobID,
			"target_version": bundle.Version,
			"profile":        bundle.Variant,
			"download_url":   downloadURL,
			"sha256":         bundle.SHA256,
		},
	}
	raw, _ := json.Marshal(envelope)
	if err := cmdPub.PublishAgentCommand(ctx, ingestInst, raw); err != nil {
		failTarget("failed to publish upgrade command: " + err.Error())
		return
	}

	deadline := time.Now().Add(nodeUpgradeStepTimeout)
	acked := false
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			failTarget("upgrade canceled")
			return
		case <-time.After(2 * time.Second):
		}

		if !acked {
			var ackPayload struct {
				Accepted     bool   `json:"accepted"`
				ErrorMessage string `json:"error_message"`
			}
			if err := kv.GetJSON(ctx, "aegis:node_upgrade:ack:"+cmdID, &ackPayload); err == nil {
				acked = true
				if !ackPayload.Accepted {
					msg := ackPayload.ErrorMessage
					if msg == "" {
						msg = "compute node rejected upgrade command"
					}
					failTarget(msg)
					return
				}
				h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
					if idx < len(j.Targets) {
						j.Targets[idx].Status = "applying"
						j.Targets[idx].Message = "bundle verified; host updater is restarting agent & runtime"
					}
				})
			}
		}

		nodeIdx := h.loadNodeIndex(ctx)
		if info, ok := nodeIdx[nodeID]; ok {
			h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
				if idx < len(j.Targets) {
					j.Targets[idx].CurrentVersion = info.agentVersion
					j.Targets[idx].RuntimeVersion = info.runtimeVersion
				}
			})
			if info.status == "online" && info.agentVersion == bundle.Version && (acked || info.lastHeartbeat.After(now.Add(3*time.Second))) {
				fin := time.Now().UTC()
				h.updateJob(ctx, jobID, func(j *NodeUpgradeBatchJob) {
					if idx < len(j.Targets) {
						j.Targets[idx].Status = "succeeded"
						j.Targets[idx].Message = fmt.Sprintf("upgraded cleanly to v%s", bundle.Version)
						j.Targets[idx].FinishedAt = &fin
					}
				})
				return
			}
		}
	}

	failTarget("timed out waiting for compute node to reconnect with target version")
}

func (h *NodeUpgradeHandler) signBundleDownloadURL(filename string, ttl time.Duration) string {
	// Reuse EvidenceSigner's HMAC formula via SignEvidenceURL + path rewrite.
	signed := h.signer.SignEvidenceURL(h.publicBaseURL, filename, "node_bundle", ttl)
	if parsed, err := url.Parse(signed); err == nil {
		base := h.publicBaseURL
		if base == "" {
			base = "http://127.0.0.1"
		}
		return fmt.Sprintf("%s/api/v1/system/node-upgrade/bundles/%s/download?%s",
			strings.TrimRight(base, "/"),
			url.PathEscape(filename),
			parsed.RawQuery,
		)
	}
	return signed
}

type nodeVersionRow struct {
	hostname       string
	ipAddr         string
	status         string
	agentVersion   string
	runtimeVersion string
	lastHeartbeat  time.Time
}

func (h *NodeUpgradeHandler) loadNodeIndex(ctx context.Context) map[string]nodeVersionRow {
	out := make(map[string]nodeVersionRow)
	if h.store == nil || h.store.Pool() == nil {
		return out
	}
	rows, err := h.store.Pool().Query(ctx, `SELECT node_id, hostname, ip_addr, status, meta, last_heartbeat_at FROM nodes`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var r nodeVersionRow
		var nodeID string
		var metaRaw []byte
		if err := rows.Scan(&nodeID, &r.hostname, &r.ipAddr, &r.status, &metaRaw, &r.lastHeartbeat); err != nil {
			continue
		}
		var meta map[string]any
		if len(metaRaw) > 0 && json.Unmarshal(metaRaw, &meta) == nil {
			if v, ok := meta["agent_version"].(string); ok {
				r.agentVersion = v
			}
			if v, ok := meta["runtime_version"].(string); ok {
				r.runtimeVersion = v
			}
		}
		out[nodeID] = r
	}
	return out
}

func (h *NodeUpgradeHandler) saveBundleMeta(ctx context.Context, info NodeBundleInfo) error {
	h.mu.Lock()
	h.memBundles[info.Filename] = info
	h.mu.Unlock()
	if kv := h.kv(); kv != nil {
		return kv.HSetJSON(ctx, redisHashNodeBundles, info.Filename, info)
	}
	return nil
}

func (h *NodeUpgradeHandler) deleteBundleMeta(ctx context.Context, filename string) {
	h.mu.Lock()
	delete(h.memBundles, filename)
	h.mu.Unlock()
	if kv := h.kv(); kv != nil {
		_ = kv.HDel(ctx, redisHashNodeBundles, filename)
	}
}

func (h *NodeUpgradeHandler) loadBundles(ctx context.Context) []NodeBundleInfo {
	items := make([]NodeBundleInfo, 0)
	if kv := h.kv(); kv != nil {
		if rawMap, err := kv.HGetAllRaw(ctx, redisHashNodeBundles); err == nil {
			for _, raw := range rawMap {
				var info NodeBundleInfo
				if json.Unmarshal([]byte(raw), &info) == nil {
					items = append(items, info)
				}
			}
		}
	} else {
		h.mu.RLock()
		for _, info := range h.memBundles {
			items = append(items, info)
		}
		h.mu.RUnlock()
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].UploadedAt.After(items[j].UploadedAt)
	})
	return items
}

func (h *NodeUpgradeHandler) findBundle(ctx context.Context, filename string) (NodeBundleInfo, bool) {
	for _, b := range h.loadBundles(ctx) {
		if b.Filename == filename {
			return b, true
		}
	}
	return NodeBundleInfo{}, false
}

func (h *NodeUpgradeHandler) saveJob(ctx context.Context, job *NodeUpgradeBatchJob) {
	cp := *job
	cp.Targets = append([]NodeUpgradeTarget(nil), job.Targets...)
	h.mu.Lock()
	h.memJobs[job.ID] = &cp
	h.mu.Unlock()
	if kv := h.kv(); kv != nil {
		_ = kv.HSetJSON(ctx, redisHashNodeJobs, job.ID, &cp)
	}
}

func (h *NodeUpgradeHandler) getJob(ctx context.Context, jobID string) *NodeUpgradeBatchJob {
	h.mu.RLock()
	if j, ok := h.memJobs[jobID]; ok {
		cp := *j
		cp.Targets = append([]NodeUpgradeTarget(nil), j.Targets...)
		h.mu.RUnlock()
		return &cp
	}
	h.mu.RUnlock()
	for _, j := range h.loadJobs(ctx) {
		if j.ID == jobID {
			cp := j
			return &cp
		}
	}
	return nil
}

func (h *NodeUpgradeHandler) updateJob(ctx context.Context, jobID string, fn func(j *NodeUpgradeBatchJob)) {
	h.mu.Lock()
	j, ok := h.memJobs[jobID]
	if !ok {
		h.mu.Unlock()
		return
	}
	fn(j)
	cp := *j
	cp.Targets = append([]NodeUpgradeTarget(nil), j.Targets...)
	h.mu.Unlock()
	if kv := h.kv(); kv != nil {
		_ = kv.HSetJSON(ctx, redisHashNodeJobs, jobID, &cp)
	}
}

func (h *NodeUpgradeHandler) loadJobs(ctx context.Context) []NodeUpgradeBatchJob {
	out := make([]NodeUpgradeBatchJob, 0)
	if kv := h.kv(); kv != nil {
		if rawMap, err := kv.HGetAllRaw(ctx, redisHashNodeJobs); err == nil {
			for _, raw := range rawMap {
				var job NodeUpgradeBatchJob
				if json.Unmarshal([]byte(raw), &job) == nil {
					out = append(out, job)
				}
			}
		}
	} else {
		h.mu.RLock()
		for _, j := range h.memJobs {
			cp := *j
			cp.Targets = append([]NodeUpgradeTarget(nil), j.Targets...)
			out = append(out, cp)
		}
		h.mu.RUnlock()
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

func extractNodeBundleManifest(path string) (NodeBundleManifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return NodeBundleManifest{}, err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return NodeBundleManifest{}, fmt.Errorf("invalid gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return NodeBundleManifest{}, fmt.Errorf("invalid tar archive: %w", err)
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		if strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
			return NodeBundleManifest{}, fmt.Errorf("unsafe archive path %q", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeReg && (clean == "manifest.json" || strings.HasSuffix(clean, "/manifest.json")) {
			data, err := io.ReadAll(io.LimitReader(tr, 1<<20))
			if err != nil {
				return NodeBundleManifest{}, err
			}
			var m NodeBundleManifest
			if err := json.Unmarshal(data, &m); err != nil {
				return NodeBundleManifest{}, fmt.Errorf("malformed manifest.json: %w", err)
			}
			if m.BundleType != "compute-node" {
				return NodeBundleManifest{}, fmt.Errorf("manifest bundle_type must be compute-node (got %q)", m.BundleType)
			}
			if !nodeVersionRe.MatchString(strings.TrimSpace(m.Version)) {
				return NodeBundleManifest{}, fmt.Errorf("invalid version %q", m.Version)
			}
			if strings.TrimSpace(m.Variant) == "" {
				m.Variant = "cpu"
			}
			return m, nil
		}
	}
	return NodeBundleManifest{}, fmt.Errorf("manifest.json not found in archive")
}

// Unused import guard for strconv if needed later
var _ = strconv.Itoa
