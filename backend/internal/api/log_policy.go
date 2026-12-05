package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/updater"
)

// LogPolicyHandler proxies admin-only VictoriaLogs operational policy reads/updates to aegis-updater.
type LogPolicyHandler struct {
	store        *postgres.Store
	updaterURL   string
	updaterToken string
	client       *http.Client
	logger       *slog.Logger
}

// NewLogPolicyHandler creates a LogPolicyHandler.
func NewLogPolicyHandler(store *postgres.Store, updaterURL, updaterToken string, log *slog.Logger) *LogPolicyHandler {
	if log == nil {
		log = slog.Default()
	}
	return &LogPolicyHandler{
		store:        store,
		updaterURL:   strings.TrimRight(strings.TrimSpace(updaterURL), "/"),
		updaterToken: strings.TrimSpace(updaterToken),
		client:       &http.Client{Timeout: 50 * time.Second},
		logger:       log,
	}
}

// Get handles GET /api/v1/system/log-policy.
func (h *LogPolicyHandler) Get(c *gin.Context) {
	if h.updaterURL == "" {
		respondOK(c, gin.H{
			"updater_connected": false,
			"policy":            updater.DefaultLogPolicy(),
		})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.updaterURL+"/internal/updater/log-policy", nil)
	if err != nil {
		respondErr(c, &domain.AppError{Code: domain.CodeInternal, Message: "failed to build log policy request", HTTPStatus: http.StatusInternalServerError})
		return
	}
	h.attachHeaders(ctx, req)
	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.WarnContext(ctx, "fetch log policy from updater failed", "err", err)
		respondOK(c, gin.H{
			"updater_connected": false,
			"policy":            updater.DefaultLogPolicy(),
		})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		respondOK(c, gin.H{
			"updater_connected": false,
			"policy":            updater.DefaultLogPolicy(),
		})
		return
	}
	var policy updater.LogPolicy
	if err := json.NewDecoder(resp.Body).Decode(&policy); err != nil {
		respondErr(c, &domain.AppError{Code: domain.CodeInternal, Message: "invalid log policy response", HTTPStatus: http.StatusBadGateway})
		return
	}
	respondOK(c, gin.H{
		"updater_connected": true,
		"policy":            policy,
	})
}

// Update handles PUT /api/v1/system/log-policy.
func (h *LogPolicyHandler) Update(c *gin.Context) {
	var reqBody updater.LogPolicy
	if err := c.ShouldBindJSON(&reqBody); err != nil {
		respondErr(c, &domain.AppError{Code: domain.CodeInvalidArgument, Message: "invalid log policy payload", HTTPStatus: http.StatusBadRequest})
		return
	}
	if err := updater.ValidateLogPolicy(reqBody); err != nil {
		respondErr(c, &domain.AppError{Code: domain.CodeInvalidArgument, Message: err.Error(), HTTPStatus: http.StatusBadRequest})
		return
	}
	if h.updaterURL == "" {
		respondErr(c, &domain.AppError{Code: domain.CodeInternal, Message: "host aegis-updater is not configured", HTTPStatus: http.StatusServiceUnavailable})
		return
	}

	rawBody, _ := json.Marshal(reqBody)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 50*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, h.updaterURL+"/internal/updater/log-policy", bytes.NewReader(rawBody))
	if err != nil {
		respondErr(c, &domain.AppError{Code: domain.CodeInternal, Message: "failed to build updater request", HTTPStatus: http.StatusInternalServerError})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	h.attachHeaders(ctx, req)

	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.ErrorContext(ctx, "update log policy via updater failed", "err", err)
		respondErr(c, &domain.AppError{Code: domain.CodeInternal, Message: "host aegis-updater is unreachable", HTTPStatus: http.StatusBadGateway})
		return
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var eb struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBytes, &eb)
		msg := eb.Error
		if msg == "" {
			msg = "failed to apply log policy"
		}
		status := http.StatusBadGateway
		code := domain.CodeInternal
		if resp.StatusCode == http.StatusBadRequest {
			status = http.StatusBadRequest
			code = domain.CodeInvalidArgument
		}
		respondErr(c, &domain.AppError{Code: code, Message: msg, HTTPStatus: status})
		return
	}

	var applied updater.LogPolicy
	if err := json.Unmarshal(respBytes, &applied); err != nil {
		applied = reqBody
	}
	if h.store != nil {
		recordAudit(c, h.store, h.logger, "system.log_policy.update", "victorialogs", "default", "update VictoriaLogs operational policy", map[string]any{
			"retention_period_days":  applied.RetentionPeriodDays,
			"max_disk_gb":            applied.MaxDiskGB,
			"future_retention_days":  applied.FutureRetentionDays,
			"memory_allowed_percent": applied.MemoryAllowedPercent,
			"max_query_duration_sec": applied.MaxQueryDurationSec,
			"max_concurrent_queries": applied.MaxConcurrentQueries,
			"logger_level":           applied.LoggerLevel,
		})
	}
	respondOK(c, gin.H{
		"updater_connected": true,
		"policy":            applied,
	})
}

func (h *LogPolicyHandler) attachHeaders(ctx context.Context, req *http.Request) {
	if h.updaterToken != "" {
		req.Header.Set("X-Updater-Token", h.updaterToken)
	}
	if tid := logger.TraceIDFromContext(ctx); tid != "" {
		req.Header.Set(logger.HeaderTraceID, tid)
	}
}

var _ = errors.Is
