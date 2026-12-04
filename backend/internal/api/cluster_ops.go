package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/updater"
)

// ComputeNodeBrief summarizes one compute node for the Server Operations overview.
type ComputeNodeBrief struct {
	NodeID           string     `json:"node_id"`
	Hostname         string     `json:"hostname"`
	Status           string     `json:"status"`
	Accelerator      string     `json:"accelerator"`
	AgentVersion     string     `json:"agent_version"`
	RuntimeVersion   string     `json:"runtime_version"`
	CPUUsagePercent  float64    `json:"cpu_usage_percent"`
	MemUsagePercent  float64    `json:"mem_usage_percent"`
	VRAMTotalMB      int32      `json:"vram_total_mb"`
	VRAMUsedMB       int32      `json:"vram_used_mb"`
	RunningStreams   int32      `json:"running_streams"`
	MaxVideoStreams  int32      `json:"max_video_streams"`
	LastHeartbeatAt  *time.Time `json:"last_heartbeat_at,omitempty"`
}

// ComputeClusterSummary aggregates compute-node capacity counts.
type ComputeClusterSummary struct {
	TotalNodes      int   `json:"total_nodes"`
	OnlineNodes     int   `json:"online_nodes"`
	OfflineNodes    int   `json:"offline_nodes"`
	RunningStreams  int32 `json:"running_streams"`
	MaxVideoStreams int32 `json:"max_video_streams"`
	VRAMTotalMB     int64 `json:"vram_total_mb"`
	VRAMUsedMB      int64 `json:"vram_used_mb"`
}

// ClusterOpsResponse is returned by GET /api/v1/system/cluster-status.
type ClusterOpsResponse struct {
	CollectedAt      time.Time                    `json:"collected_at"`
	UpdaterConnected bool                         `json:"updater_connected"`
	UpdaterError     string                       `json:"updater_error,omitempty"`
	Host             *updater.HostMetrics         `json:"host,omitempty"`
	SwarmNodes       []updater.SwarmNodeStatus    `json:"swarm_nodes"`
	SwarmServices    []updater.SwarmServiceStatus `json:"swarm_services"`
	Components       []SystemComponentHealth      `json:"components"`
	ComputeSummary   ComputeClusterSummary        `json:"compute_summary"`
	ComputeNodes     []ComputeNodeBrief           `json:"compute_nodes"`
}

// ClusterOpsHandler serves read-only server and cluster status telemetry for administrators.
type ClusterOpsHandler struct {
	store        *postgres.Store
	governance   *GovernanceHandler
	updaterURL   string
	updaterToken string
	client       *http.Client
	logger       *slog.Logger
}

// NewClusterOpsHandler creates a ClusterOpsHandler.
func NewClusterOpsHandler(store *postgres.Store, gov *GovernanceHandler, updaterURL, updaterToken string, log *slog.Logger) *ClusterOpsHandler {
	if log == nil {
		log = slog.Default()
	}
	return &ClusterOpsHandler{
		store:        store,
		governance:   gov,
		updaterURL:   strings.TrimRight(strings.TrimSpace(updaterURL), "/"),
		updaterToken: strings.TrimSpace(updaterToken),
		client:       &http.Client{Timeout: 8 * time.Second},
		logger:       log,
	}
}

// Status returns aggregated platform server, Swarm service, middleware, and compute-node telemetry.
func (h *ClusterOpsHandler) Status(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	resp := ClusterOpsResponse{
		CollectedAt:   time.Now().UTC(),
		SwarmNodes:    []updater.SwarmNodeStatus{},
		SwarmServices: []updater.SwarmServiceStatus{},
		Components:    []SystemComponentHealth{},
		ComputeNodes:  []ComputeNodeBrief{},
	}

	if h.governance != nil {
		resp.Components = h.governance.ProbeComponents(ctx)
	}

	// 1. Fetch host & Swarm telemetry from host-side aegis-updater (graceful degrade if unavailable)
	if h.updaterURL != "" {
		cs, err := h.fetchUpdaterClusterStatus(ctx)
		if err != nil {
			resp.UpdaterConnected = false
			resp.UpdaterError = err.Error()
			h.logger.Warn("fetch updater cluster status failed", "err", err)
		} else {
			resp.UpdaterConnected = true
			hostCopy := cs.Host
			resp.Host = &hostCopy
			if cs.SwarmNodes != nil {
				resp.SwarmNodes = cs.SwarmNodes
			}
			if cs.SwarmServices != nil {
				resp.SwarmServices = cs.SwarmServices
			}
		}
	}

	// 2. Summarize compute nodes from PostgreSQL
	if h.store != nil {
		if nodes, err := h.store.Queries().ListAgentNodes(ctx); err == nil {
			for _, n := range nodes {
				var meta struct {
					AgentVersion    string  `json:"agent_version"`
					RuntimeVersion  string  `json:"runtime_version"`
					CPUPercent      float64 `json:"cpu_percent"`
					CPUUsagePercent float64 `json:"cpu_usage_percent"`
					MemPercent      float64 `json:"mem_percent"`
					MemUsagePercent float64 `json:"mem_usage_percent"`
				}
				if len(n.Meta) > 0 {
					_ = json.Unmarshal(n.Meta, &meta)
				}
				cpuPct := meta.CPUUsagePercent
				if cpuPct == 0 {
					cpuPct = meta.CPUPercent
				}
				memPct := meta.MemUsagePercent
				if memPct == 0 {
					memPct = meta.MemPercent
				}
				brief := ComputeNodeBrief{
					NodeID:          n.NodeID,
					Hostname:        n.Hostname,
					Status:          n.Status,
					Accelerator:     n.Accelerator,
					AgentVersion:    meta.AgentVersion,
					RuntimeVersion:  meta.RuntimeVersion,
					CPUUsagePercent: cpuPct,
					MemUsagePercent: memPct,
					VRAMTotalMB:     n.VramTotalMb,
					VRAMUsedMB:      n.VramTotalMb - n.VramFreeMb,
					RunningStreams:  n.RunningStreams,
					MaxVideoStreams: n.MaxVideoStreams,
					LastHeartbeatAt: n.LastHeartbeatAt,
				}
				if brief.VRAMUsedMB < 0 {
					brief.VRAMUsedMB = 0
				}
				resp.ComputeNodes = append(resp.ComputeNodes, brief)
				resp.ComputeSummary.TotalNodes++
				if n.Status == domain.NodeStatusOnline {
					resp.ComputeSummary.OnlineNodes++
				} else {
					resp.ComputeSummary.OfflineNodes++
				}
				resp.ComputeSummary.RunningStreams += n.RunningStreams
				resp.ComputeSummary.MaxVideoStreams += n.MaxVideoStreams
				resp.ComputeSummary.VRAMTotalMB += int64(n.VramTotalMb)
				resp.ComputeSummary.VRAMUsedMB += int64(brief.VRAMUsedMB)
			}
		}
	}

	respondOK(c, resp)
}

func (h *ClusterOpsHandler) fetchUpdaterClusterStatus(ctx context.Context) (updater.ClusterStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.updaterURL+"/internal/updater/cluster-status", nil)
	if err != nil {
		return updater.ClusterStatus{}, err
	}
	if h.updaterToken != "" {
		req.Header.Set("X-Updater-Token", h.updaterToken)
	}
	res, err := h.client.Do(req)
	if err != nil {
		return updater.ClusterStatus{}, fmt.Errorf("updater unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return updater.ClusterStatus{}, fmt.Errorf("updater returned HTTP %d", res.StatusCode)
	}
	var cs updater.ClusterStatus
	if err := json.NewDecoder(res.Body).Decode(&cs); err != nil {
		return updater.ClusterStatus{}, fmt.Errorf("invalid updater telemetry payload")
	}
	return cs, nil
}
