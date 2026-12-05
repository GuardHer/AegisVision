package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/platform/mediamtx"
	"aegisvision/backend/internal/platform/postgres"
	platformredis "aegisvision/backend/internal/platform/redis"
	"aegisvision/backend/internal/platform/storage"
	"aegisvision/backend/internal/platform/telemetry"
	"aegisvision/backend/internal/version"
)

// CacheStore combines Redis operations needed by aegis-api.
type CacheStore interface {
	AuthCache
	StreamTokenReader
	SetStreamToken(ctx context.Context, kind, token string, payload platformredis.StreamTokenPayload, ttl time.Duration) error
}

// EventPublisher abstracts RabbitMQ publishing needed by aegis-api.
type EventPublisher interface {
	PublishConfigEvent(ctx context.Context, body []byte) error
	PublishAlarm(ctx context.Context, body []byte) error
}

// RouterDeps aggregates explicit dependencies for constructing the aegis-api Gin engine.
type RouterDeps struct {
	Store           *postgres.Store
	Cache           CacheStore
	Publisher       EventPublisher
	Storage         storage.ObjectStorage
	MediaMTX        *mediamtx.Client
	Tokens          *auth.TokenManager
	Signer          *auth.EvidenceSigner
	Health          *telemetry.Health
	Logger          *slog.Logger
	RefreshTokenTTL time.Duration
	PublicBaseURL    string
	UpdaterURL       string
	UpdaterToken     string
	OpsSessionSecret string
	AgentToken       string
}

type configEventPayload struct {
	Type      string    `json:"type"`
	Resource  string    `json:"resource"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
}

func emitConfigEvent(ctx context.Context, pub EventPublisher, log *slog.Logger, resource, eventType, id string) {
	if pub == nil {
		return
	}
	raw, err := json.Marshal(configEventPayload{
		Type:      eventType,
		Resource:  resource,
		ID:        id,
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		return
	}
	if err := pub.PublishConfigEvent(ctx, raw); err != nil && log != nil {
		log.Warn("failed to publish config event", "resource", resource, "id", id, "err", err)
	}
}

// NewRouter constructs the complete aegis-api HTTP router with RBAC and internal callbacks.
func NewRouter(deps RouterDeps) *gin.Engine {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}

	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		c.Header("X-Aegis-Version", version.Current("aegis-api").Version)
		c.Next()
	})
	r.Use(requestLoggerMiddleware(deps.Logger))

	// Probes & Prometheus metrics
	if deps.Health != nil {
		h := deps.Health.Handler()
		r.GET("/healthz", gin.WrapH(h))
		r.GET("/readyz", gin.WrapH(h))
		r.GET("/metrics", gin.WrapH(h))
	}

	// Internal MediaMTX external authentication callback (not exposed by Nginx)
	if deps.Cache != nil {
		r.POST("/internal/mediamtx/auth", NewMediaMTXAuthHandler(deps.Cache))
	}

	authH := NewAuthHandler(deps.Store, deps.Tokens, deps.Cache, deps.RefreshTokenTTL)
	usersH := NewUsersHandler(deps.Store, deps.Cache)
	zonesH := NewZonesHandler(deps.Store, deps.Cache, deps.Publisher, deps.Logger)
	schedulesH := NewSchedulesHandler(deps.Store, deps.Publisher, deps.Logger)
	presetsH := NewPresetsHandler(deps.Store)
	dashboardH := NewDashboardHandler(deps.Store)
	analyticsH := NewAnalyticsHandler(deps.Store, deps.Logger)
	opsH := NewOperatorsHandler(deps.Store, deps.Storage, deps.Signer, deps.Publisher, deps.Logger)
	pipesH := NewPipelinesHandler(deps.Store, deps.Publisher, deps.Logger)
	camsH := NewCamerasHandler(deps.Store, deps.Cache, deps.MediaMTX, deps.Publisher, deps.Logger)
	rulesH := NewRulesHandler(deps.Store, deps.Publisher, deps.Logger)
	nodesH := NewNodesTasksHandler(deps.Store, deps.Publisher, deps.Logger)
	alarmsH := NewAlarmsHandler(deps.Store, deps.Storage, deps.Publisher, deps.Logger)
	datasetsH := NewDatasetsHandler(deps.Store, deps.Storage, deps.Logger)
	governanceH := NewGovernanceHandler(deps.Store, deps.Cache, deps.MediaMTX, deps.Storage, deps.Logger)
	channelsH := NewChannelsHandler(deps.Store, deps.Publisher, nil, deps.Logger)
	upgradeH := NewUpgradeHandler(deps.UpdaterURL, deps.UpdaterToken, deps.Logger)
	clusterOpsH := NewClusterOpsHandler(deps.Store, governanceH, deps.UpdaterURL, deps.UpdaterToken, deps.Logger)
	logPolicyH := NewLogPolicyHandler(deps.Store, deps.UpdaterURL, deps.UpdaterToken, deps.Logger)
	opsAuthH := NewOpsAuthHandler(deps.OpsSessionSecret, deps.AgentToken)
	r.GET("/internal/ops-auth", opsAuthH.VerifySession)
	r.GET("/internal/agent-auth", opsAuthH.VerifyAgentToken)
	nodeUpgradeH := NewNodeUpgradeHandler(deps.Store, deps.Cache, deps.Publisher, deps.Storage, deps.Signer, deps.PublicBaseURL, deps.Logger)
	evidenceH := NewEvidenceHandler(deps.Store.Queries(), deps.Storage, deps.Tokens, deps.Cache, deps.Signer)
	evidenceH.SetScopeStore(deps.Store)

	v1 := r.Group("/api/v1")

	// Public system version & auth endpoints
	v1.GET("/system/version", func(c *gin.Context) {
		c.JSON(http.StatusOK, version.Current("aegis-api"))
	})
	v1.POST("/auth/login", authH.Login)
	v1.POST("/auth/refresh", authH.Refresh)

	// Evidence, operator artifact & compute-node bundle proxy endpoints (signed HMAC URLs)
	v1.GET("/evidence/:alarm_id/image", evidenceH.ServeImage)
	v1.GET("/evidence/:alarm_id/video", evidenceH.ServeVideo)
	v1.GET("/operator-versions/:version_id/artifact", opsH.ServeArtifact)
	v1.GET("/system/node-upgrade/bundles/:filename/download", nodeUpgradeH.DownloadBundle)

	// Authenticated routes
	authed := v1.Group("")
	authed.Use(auth.AuthMiddleware(deps.Tokens, deps.Cache))

	allRoles := auth.RequireRoles(domain.RoleAdmin, domain.RoleOperator, domain.RoleViewer)
	opRoles := auth.RequireRoles(domain.RoleAdmin, domain.RoleOperator)
	adminOnly := auth.RequireRoles(domain.RoleAdmin)

	// Self auth
	authed.POST("/auth/logout", allRoles, authH.Logout)
	authed.GET("/auth/me", allRoles, authH.Me)

	// Users (admin only)
	authed.GET("/users", adminOnly, usersH.List)
	authed.POST("/users", adminOnly, usersH.Create)
	authed.PUT("/users/:id", adminOnly, usersH.Update)
	authed.DELETE("/users/:id", adminOnly, usersH.Delete)
	authed.POST("/users/:id/reset-password", adminOnly, usersH.ResetPassword)
	authed.GET("/users/:id/zones", adminOnly, usersH.GetZones)
	authed.PUT("/users/:id/zones", adminOnly, usersH.UpdateZones)

	// Operator Registry, packages & behavior templates
	authed.GET("/operators", allRoles, opsH.ListOperators)
	authed.POST("/operators", adminOnly, opsH.CreateOperator)
	authed.PUT("/operators/:id", adminOnly, opsH.UpdateOperator)
	authed.DELETE("/operators/:id", adminOnly, opsH.DeleteOperator)
	authed.GET("/operators/:id/versions", allRoles, opsH.ListVersions)
	authed.GET("/operator-versions", allRoles, opsH.ListAllVersions)
	authed.POST("/operators/upload", adminOnly, opsH.UploadPackage)
	authed.POST("/operators/upload/preview", adminOnly, opsH.PreviewUploadPackages)
	authed.POST("/operators/upload/batch", adminOnly, opsH.BatchUploadPackages)
	authed.PATCH("/operator-versions/:version_id", adminOnly, opsH.UpdateVersion)
	authed.DELETE("/operator-versions/:version_id", adminOnly, opsH.DeleteVersion)
	authed.GET("/operator-versions/:version_id/rollout-preview", adminOnly, opsH.RolloutPreview)
	authed.POST("/operator-versions/:version_id/rollout", adminOnly, opsH.RolloutVersion)
	authed.GET("/behavior-templates", allRoles, opsH.ListBehaviorTemplates)
	authed.POST("/behavior-templates", adminOnly, opsH.CreateBehaviorTemplate)
	authed.PUT("/behavior-templates/:id", adminOnly, opsH.UpdateBehaviorTemplate)
	authed.DELETE("/behavior-templates/:id", adminOnly, opsH.DeleteBehaviorTemplate)
	authed.POST("/behavior-templates/:id/sync", adminOnly, opsH.SyncBehaviorTemplate)

	// Operations dashboard, analytics & monitor tour presets
	authed.GET("/dashboard/overview", allRoles, dashboardH.Overview)
	authed.GET("/analytics/summary", allRoles, analyticsH.Summary)
	authed.GET("/analytics/export", allRoles, analyticsH.Export)
	authed.GET("/monitor/presets", allRoles, presetsH.List)
	authed.POST("/monitor/presets", allRoles, presetsH.Create)
	authed.PUT("/monitor/presets/:id", allRoles, presetsH.Update)
	authed.DELETE("/monitor/presets/:id", allRoles, presetsH.Delete)

	// Spatial zones tree
	authed.GET("/zones/tree", allRoles, zonesH.GetTree)
	authed.POST("/zones", adminOnly, zonesH.Create)
	authed.PUT("/zones/:id", adminOnly, zonesH.Update)
	authed.DELETE("/zones/:id", adminOnly, zonesH.Delete)

	// Arming schedules
	authed.GET("/schedules", allRoles, schedulesH.List)
	authed.POST("/schedules", adminOnly, schedulesH.Create)
	authed.PUT("/schedules/:id", adminOnly, schedulesH.Update)
	authed.DELETE("/schedules/:id", adminOnly, schedulesH.Delete)

	// Cameras, stream token, ROIs, rules
	authed.GET("/cameras", allRoles, camsH.ListCameras)
	authed.POST("/cameras", adminOnly, camsH.CreateCamera)
	authed.POST("/cameras/batch", adminOnly, camsH.BatchUpdate)
	authed.POST("/cameras/import", adminOnly, camsH.ImportCSV)
	authed.GET("/cameras/:id", allRoles, camsH.GetCamera)
	authed.PUT("/cameras/:id", adminOnly, camsH.UpdateCamera)
	authed.DELETE("/cameras/:id", adminOnly, camsH.DeleteCamera)
	authed.POST("/cameras/:id/stream-token", allRoles, camsH.CreateStreamToken)

	authed.GET("/cameras/:id/rois", allRoles, camsH.ListROIs)
	authed.POST("/cameras/:id/rois", adminOnly, camsH.CreateROI)
	authed.PUT("/rois/:roi_id", adminOnly, camsH.UpdateROI)
	authed.DELETE("/rois/:roi_id", adminOnly, camsH.DeleteROI)

	authed.GET("/cameras/:id/rules", allRoles, rulesH.ListByCamera)
	authed.POST("/cameras/:id/rules", adminOnly, rulesH.Create)
	authed.PUT("/rules/:rule_id", adminOnly, rulesH.Update)
	authed.DELETE("/rules/:rule_id", adminOnly, rulesH.Delete)

	authed.GET("/cameras/:id/pipeline", allRoles, pipesH.GetPipeline)
	authed.PUT("/cameras/:id/pipeline", adminOnly, pipesH.SavePipeline)
	authed.POST("/cameras/:id/pipeline/compile-preview", allRoles, pipesH.CompilePreview)

	// Compute nodes, operator deployments & single-camera pipeline tasks (admin only)
	authed.GET("/nodes", adminOnly, nodesH.ListNodes)
	authed.GET("/nodes/compatibility", allRoles, nodesH.CheckNodesCompatibility)
	authed.GET("/nodes/:node_id", adminOnly, nodesH.GetNode)
	authed.DELETE("/nodes/:node_id", adminOnly, nodesH.DeleteNode)
	authed.PATCH("/nodes/:node_id", adminOnly, nodesH.UpdateNodeConfig)
	authed.PUT("/nodes/:node_id/status", adminOnly, nodesH.UpdateNodeConfig)
	authed.GET("/nodes/:node_id/operators", adminOnly, nodesH.ListNodeOperators)
	authed.POST("/nodes/:node_id/operators/deploy", adminOnly, nodesH.DeployNodeOperators)
	authed.POST("/nodes/:node_id/operators/unload", adminOnly, nodesH.UnloadNodeOperator)
	authed.GET("/tasks", adminOnly, nodesH.ListTasks)
	authed.POST("/tasks/:id/reschedule", adminOnly, nodesH.RescheduleTask)

	// Alarms & deliveries
	authed.GET("/alarms", allRoles, alarmsH.List)
	authed.POST("/alarms/batch-handle", opRoles, alarmsH.BatchHandle)
	authed.POST("/alarms/export", allRoles, alarmsH.Export)
	authed.GET("/alarms/:id", allRoles, alarmsH.Get)
	authed.POST("/alarms/:id/handle", opRoles, alarmsH.Handle)
	authed.GET("/alarms/:id/deliveries", allRoles, alarmsH.ListDeliveries)
	authed.POST("/deliveries/:delivery_id/retry", opRoles, alarmsH.RetryDelivery)

	// False-positive training datasets (admin & operator)
	authed.GET("/datasets/false-positives", opRoles, datasetsH.ListFalsePositives)
	authed.POST("/datasets/export", opRoles, datasetsH.ExportFalsePositives)

	// Alarm channels (admin only; reset allowed for operator/admin)
	authed.GET("/channels", adminOnly, channelsH.List)
	authed.POST("/channels", adminOnly, channelsH.Create)
	authed.PUT("/channels/:id", adminOnly, channelsH.Update)
	authed.DELETE("/channels/:id", adminOnly, channelsH.Delete)
	authed.POST("/channels/:id/test", adminOnly, channelsH.Test)
	authed.POST("/channels/:id/reset", opRoles, channelsH.Reset)

	// Governance: audit logs, global settings, system health, and air-gapped system upgrade
	authed.GET("/audit-logs", adminOnly, governanceH.ListAuditLogs)
	authed.GET("/settings", allRoles, governanceH.GetSettings)
	authed.PUT("/settings", adminOnly, governanceH.UpdateSettings)
	authed.GET("/system/health", adminOnly, governanceH.SystemHealth)
	authed.GET("/system/cluster-status", adminOnly, clusterOpsH.Status)
	authed.POST("/system/ops-session", adminOnly, opsAuthH.CreateSession)
	authed.GET("/system/log-policy", adminOnly, logPolicyH.Get)
	authed.PUT("/system/log-policy", adminOnly, logPolicyH.Update)
	authed.GET("/system/upgrade/status", adminOnly, upgradeH.Status)
	authed.POST("/system/upgrade/upload", adminOnly, upgradeH.Upload)
	authed.DELETE("/system/upgrade/bundles/:filename", adminOnly, upgradeH.DeleteBundle)
	authed.POST("/system/upgrade/apply", adminOnly, upgradeH.Apply)
	authed.POST("/system/upgrade/rollback", adminOnly, upgradeH.Rollback)
	authed.GET("/system/node-upgrade/bundles", adminOnly, nodeUpgradeH.ListBundles)
	authed.POST("/system/node-upgrade/bundles", adminOnly, nodeUpgradeH.UploadBundle)
	authed.DELETE("/system/node-upgrade/bundles/:filename", adminOnly, nodeUpgradeH.DeleteBundle)
	authed.GET("/system/node-upgrade/jobs", adminOnly, nodeUpgradeH.ListJobs)
	authed.POST("/system/node-upgrade/jobs", adminOnly, nodeUpgradeH.StartBatchJob)

	return r
}

func requestLoggerMiddleware(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		traceID := logger.SanitizeTraceID(c.GetHeader(logger.HeaderTraceID))
		if traceID == "" {
			traceID = logger.SanitizeTraceID(c.GetHeader("X-Request-Id"))
		}
		if traceID == "" {
			traceID = logger.NewTraceID()
		}
		c.Request = c.Request.WithContext(logger.WithTraceID(c.Request.Context(), traceID))
		c.Header(logger.HeaderTraceID, traceID)
		c.Header("X-Request-Id", traceID)

		c.Next()

		status := c.Writer.Status()
		level := slog.LevelInfo
		if status >= http.StatusInternalServerError {
			level = slog.LevelError
		} else if status >= http.StatusBadRequest {
			level = slog.LevelWarn
		}
		log.Log(c.Request.Context(), level, "http request",
			"trace_id", traceID,
			"request_id", traceID,
			"method", c.Request.Method,
			"path", c.FullPath(),
			"status", status,
			"latency_ms", time.Since(start).Milliseconds(),
		)
	}
}
