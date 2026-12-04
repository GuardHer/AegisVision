package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/updater"
)

func TestClusterOpsHandler_GracefulDegradeWithoutUpdater(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	gov := NewGovernanceHandler(nil, nil, nil, nil, nil)
	h := NewClusterOpsHandler(nil, gov, "", "", nil)
	r.GET("/api/v1/system/cluster-status", h.Status)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/cluster-status", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 when updater unconfigured, got %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int                `json:"code"`
		Data ClusterOpsResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if env.Data.UpdaterConnected {
		t.Fatalf("expected updater_connected=false, got true")
	}
	if len(env.Data.Components) != 4 {
		t.Fatalf("expected 4 component checks, got %d", len(env.Data.Components))
	}
}

func TestClusterOpsHandler_AggregatesUpdaterTelemetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mockUpdater := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/updater/cluster-status" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Updater-Token") != "tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(updater.ClusterStatus{
			CollectedAt: time.Now().UTC(),
			Host: updater.HostMetrics{
				Hostname:         "platform-01",
				CPUCores:         8,
				CPUUsagePercent:  23.5,
				MemTotalMB:       16384,
				MemUsedMB:        6144,
				MemUsagePercent:  37.5,
				DiskTotalGB:      200,
				DiskUsedGB:       80,
				DiskUsagePercent: 40,
			},
			SwarmNodes: []updater.SwarmNodeStatus{
				{ID: "n1", Hostname: "platform-01", Addr: "192.168.10.11", Role: "manager", IsLeader: true, Status: "ready", Availability: "active", CPUCores: 8, MemoryMB: 16384},
			},
			SwarmServices: []updater.SwarmServiceStatus{
				{ID: "s1", Name: "aegis-app_aegis-api", Stack: "aegis-app", Mode: "replicated", ReplicasRunning: 2, ReplicasDesired: 2, Healthy: true},
			},
		})
	}))
	defer mockUpdater.Close()

	r := gin.New()
	gov := NewGovernanceHandler(nil, nil, nil, nil, nil)
	h := NewClusterOpsHandler(nil, gov, mockUpdater.URL, "tok-123", nil)
	r.GET("/api/v1/system/cluster-status", h.Status)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/cluster-status", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int                `json:"code"`
		Data ClusterOpsResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !env.Data.UpdaterConnected || env.Data.Host == nil || env.Data.Host.Hostname != "platform-01" {
		t.Fatalf("expected updater connected with host metrics, got %+v", env.Data)
	}
	if len(env.Data.SwarmNodes) != 1 || len(env.Data.SwarmServices) != 1 || !env.Data.SwarmServices[0].Healthy {
		t.Fatalf("unexpected swarm telemetry: nodes=%+v svcs=%+v", env.Data.SwarmNodes, env.Data.SwarmServices)
	}
}
