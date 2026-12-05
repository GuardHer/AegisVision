package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/version"
)

// UpgradeHandler proxies admin-only system upgrade requests to the host-side aegis-updater daemon.
type UpgradeHandler struct {
	baseURL      string
	token        string
	client       *http.Client
	uploadClient *http.Client
	logger       *slog.Logger
}

// NewUpgradeHandler constructs a new UpgradeHandler.
func NewUpgradeHandler(baseURL, token string, log *slog.Logger) *UpgradeHandler {
	if log == nil {
		log = slog.Default()
	}
	return &UpgradeHandler{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
		uploadClient: &http.Client{
			Timeout: 10 * time.Minute,
		},
		logger: log,
	}
}

func (h *UpgradeHandler) configured() bool {
	return h.baseURL != ""
}

func updaterUnavailableErr(msg string, status int) *domain.AppError {
	return &domain.AppError{
		Code:       domain.CodeInternal,
		HTTPStatus: status,
		GRPCCode:   domain.GRPCCodeInternal,
		Message:    msg,
	}
}

// Status returns current host version state, uploaded bundles, and upgrade job progress.
func (h *UpgradeHandler) Status(c *gin.Context) {
	if !h.configured() {
		respondOK(c, gin.H{
			"configured":         false,
			"current_version":    version.Current("aegis-api").Version,
			"previous_version":   "",
			"available_releases": []string{},
			"uploaded_bundles":   []any{},
			"job":                nil,
		})
		return
	}
	h.proxy(c, h.client, http.MethodGet, "/internal/updater/status", false)
}

// Upload streams a multipart upgrade tarball directly to aegis-updater.
func (h *UpgradeHandler) Upload(c *gin.Context) {
	if !h.configured() {
		respondErr(c, updaterUnavailableErr("system updater is not configured", http.StatusServiceUnavailable))
		return
	}
	h.proxy(c, h.uploadClient, http.MethodPost, "/internal/updater/upload", true)
}

// DeleteBundle deletes an uploaded upgrade tarball from the host bundles directory.
func (h *UpgradeHandler) DeleteBundle(c *gin.Context) {
	if !h.configured() {
		respondErr(c, updaterUnavailableErr("system updater is not configured", http.StatusServiceUnavailable))
		return
	}
	filename := url.PathEscape(c.Param("filename"))
	h.proxy(c, h.client, http.MethodDelete, "/internal/updater/bundles/"+filename, false)
}

// Apply triggers an asynchronous zero-downtime upgrade from an uploaded bundle.
func (h *UpgradeHandler) Apply(c *gin.Context) {
	if !h.configured() {
		respondErr(c, updaterUnavailableErr("system updater is not configured", http.StatusServiceUnavailable))
		return
	}
	h.proxy(c, h.client, http.MethodPost, "/internal/updater/apply", true)
}

// Rollback triggers an asynchronous zero-downtime rollback.
func (h *UpgradeHandler) Rollback(c *gin.Context) {
	if !h.configured() {
		respondErr(c, updaterUnavailableErr("system updater is not configured", http.StatusServiceUnavailable))
		return
	}
	h.proxy(c, h.client, http.MethodPost, "/internal/updater/rollback", true)
}

func (h *UpgradeHandler) proxy(c *gin.Context, client *http.Client, method, path string, forwardBody bool) {
	var body io.Reader
	if forwardBody {
		body = c.Request.Body
	}
	ctx := c.Request.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, h.baseURL+path, body)
	if err != nil {
		h.logger.Error("build updater proxy request failed", "path", path, "err", err)
		respondErr(c, updaterUnavailableErr("failed to reach system updater", http.StatusBadGateway))
		return
	}
	if h.token != "" {
		req.Header.Set("X-Updater-Token", h.token)
	}
	if tid := logger.TraceIDFromContext(ctx); tid != "" {
		req.Header.Set(logger.HeaderTraceID, tid)
	}
	if ct := c.GetHeader("Content-Type"); forwardBody && ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if forwardBody && c.Request.ContentLength > 0 {
		req.ContentLength = c.Request.ContentLength
	}

	resp, err := client.Do(req)
	if err != nil {
		h.logger.Warn("updater upstream request failed", "path", path, "err", err)
		respondErr(c, updaterUnavailableErr("system updater is unreachable", http.StatusBadGateway))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		h.logger.Warn("read updater response failed", "path", path, "err", err)
		respondErr(c, updaterUnavailableErr("failed to read updater response", http.StatusBadGateway))
		return
	}

	if resp.StatusCode >= 400 {
		msg := "system updater request failed"
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error != "" {
			msg = errPayload.Error
		}
		code := domain.CodeInternal
		switch resp.StatusCode {
		case http.StatusBadRequest:
			code = domain.CodeInvalidArgument
		case http.StatusUnauthorized:
			code = domain.CodeUnauthorized
		case http.StatusForbidden:
			code = domain.CodeForbidden
		case http.StatusNotFound:
			code = domain.CodeNotFound
		case http.StatusConflict:
			code = domain.CodeConflict
		}
		c.JSON(resp.StatusCode, Envelope{
			Code:    code,
			Message: msg,
		})
		return
	}

	var data any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &data)
	}
	c.JSON(resp.StatusCode, Envelope{
		Code:    domain.CodeOK,
		Message: "ok",
		Data:    data,
	})
}
