package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseSwarmNodes(t *testing.T) {
	raw := `[
		{
			"ID": "node-worker-2",
			"Spec": {"Role": "worker", "Availability": "active", "Labels": {"aegis_media": "true"}},
			"Description": {"Hostname": "aegis-node-02", "Resources": {"NanoCPUs": 8000000000, "MemoryBytes": 17179869184}, "Engine": {"EngineVersion": "27.5.1"}},
			"Status": {"State": "ready", "Addr": "192.168.10.12"}
		},
		{
			"ID": "node-mgr-1",
			"Spec": {"Role": "manager", "Availability": "active", "Labels": {"aegis_db": "primary"}},
			"Description": {"Hostname": "aegis-node-01", "Resources": {"NanoCPUs": 4000000000, "MemoryBytes": 8589934592}, "Engine": {"EngineVersion": "27.5.1"}},
			"Status": {"State": "ready", "Addr": "192.168.10.11"},
			"ManagerStatus": {"Leader": true, "Reachability": "reachable"}
		}
	]`
	nodes, err := ParseSwarmNodes([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSwarmNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(nodes))
	}
	if !nodes[0].IsLeader || nodes[0].Hostname != "aegis-node-01" || nodes[0].CPUCores != 4 || nodes[0].MemoryMB != 8192 {
		t.Fatalf("unexpected leader node: %+v", nodes[0])
	}
	if nodes[1].Hostname != "aegis-node-02" || nodes[1].Labels["aegis_media"] != "true" || nodes[1].CPUCores != 8 {
		t.Fatalf("unexpected worker node: %+v", nodes[1])
	}
}

func TestParseSwarmServices(t *testing.T) {
	raw := `{"ID":"s1","Name":"aegis-app_aegis-api","Mode":"replicated","Replicas":"2/2","Image":"192.168.10.11:5000/aegisvision/aegis-api:0.1.3"}
{"ID":"s2","Name":"aegis-app_aegis-ws","Mode":"replicated","Replicas":"1/2","Image":"192.168.10.11:5000/aegisvision/aegis-ws:0.1.3"}
{"ID":"s3","Name":"aegis-infra_postgres","Mode":"replicated","Replicas":"1/1","Image":"postgres:16-alpine"}`

	svcs, err := ParseSwarmServices([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSwarmServices: %v", err)
	}
	if len(svcs) != 3 {
		t.Fatalf("expected 3 services, got %d", len(svcs))
	}
	if !svcs[0].Healthy || svcs[0].ReplicasRunning != 2 || svcs[0].ReplicasDesired != 2 {
		t.Fatalf("expected aegis-api healthy 2/2, got %+v", svcs[0])
	}
	if svcs[1].Healthy || svcs[1].ReplicasRunning != 1 || svcs[1].ReplicasDesired != 2 {
		t.Fatalf("expected aegis-ws degraded 1/2, got %+v", svcs[1])
	}
	if svcs[2].Stack != "aegis-infra" || !svcs[2].Healthy {
		t.Fatalf("expected postgres healthy in aegis-infra, got %+v", svcs[2])
	}
}

func TestClusterStatusAndHostMetricsEndpointsRequireAuth(t *testing.T) {
	tmp := t.TempDir()
	svc, err := NewService(Config{
		Token:      "secret-token",
		BundlesDir: tmp + "/bundles",
		StateDir:   tmp + "/state",
		WebRoot:    tmp + "/web",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler := svc.Handler()

	// Unauthenticated request rejected
	req := httptest.NewRequest(http.MethodGet, "/internal/updater/cluster-status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Authenticated host-metrics succeeds
	req2 := httptest.NewRequest(http.MethodGet, "/internal/updater/host-metrics", nil)
	req2.Header.Set("X-Updater-Token", "secret-token")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for host-metrics, got %d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestTelemetryCacheReturnsClonedSnapshotImmediately(t *testing.T) {
	tmp := t.TempDir()
	svc, err := NewService(Config{
		Token:      "secret-token",
		BundlesDir: tmp + "/bundles",
		StateDir:   tmp + "/state",
		WebRoot:    tmp + "/web",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	now := time.Now().UTC()
	svc.telemetryMu.Lock()
	svc.cachedCluster = &ClusterStatus{
		CollectedAt: now,
		Host:        HostMetrics{Hostname: "cached-host", CPUCores: 16},
		SwarmNodes: []SwarmNodeStatus{
			{ID: "n1", Hostname: "cached-host", HostMetrics: &HostMetrics{Hostname: "cached-host", CPUCores: 16}},
		},
		SwarmServices: []SwarmServiceStatus{
			{ID: "s1", Name: "aegis-app_aegis-api", Stack: "aegis-app", ReplicasRunning: 2, ReplicasDesired: 2, Healthy: true},
		},
	}
	svc.cachedHost = &HostMetrics{Hostname: "cached-host", CPUCores: 16}
	svc.cachedHostAt = now
	svc.telemetryMu.Unlock()

	start := time.Now()
	got := svc.GetClusterStatus(context.Background())
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected cached GetClusterStatus to return immediately, took %v", elapsed)
	}
	if got.Host.Hostname != "cached-host" || len(got.SwarmNodes) != 1 || len(got.SwarmServices) != 1 {
		t.Fatalf("unexpected cached cluster status: %+v", got)
	}

	// Mutating returned snapshot must not corrupt the cached copy
	got.SwarmNodes[0].Hostname = "mutated"
	got2 := svc.GetClusterStatus(context.Background())
	if got2.SwarmNodes[0].Hostname != "cached-host" {
		t.Fatalf("expected cloned snapshot, cache was mutated: %+v", got2.SwarmNodes[0])
	}

	host := svc.GetHostMetrics()
	if host.Hostname != "cached-host" || host.CPUCores != 16 {
		t.Fatalf("unexpected cached host metrics: %+v", host)
	}
}

func TestCollectClusterStatusSkipsSwarmQueriesOnWorker(t *testing.T) {
	tmp := t.TempDir()
	probeCalls := 0
	nodesCalls := 0
	servicesCalls := 0

	svc, err := NewService(Config{
		Token:      "secret-token",
		BundlesDir: tmp + "/bundles",
		StateDir:   tmp + "/state",
		WebRoot:    tmp + "/web",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.swarmManagerProbe = func(ctx context.Context) bool {
		probeCalls++
		return false
	}
	svc.swarmNodesInspector = func(ctx context.Context) []SwarmNodeStatus {
		nodesCalls++
		return []SwarmNodeStatus{{ID: "should-not-be-called"}}
	}
	svc.swarmServicesLister = func(ctx context.Context) []SwarmServiceStatus {
		servicesCalls++
		return []SwarmServiceStatus{{ID: "should-not-be-called"}}
	}

	got1 := svc.CollectClusterStatus(context.Background())
	got2 := svc.CollectClusterStatus(context.Background())

	if probeCalls != 1 {
		t.Fatalf("expected swarmManagerProbe to be cached across rapid calls (1 call), got %d", probeCalls)
	}
	if nodesCalls != 0 || servicesCalls != 0 {
		t.Fatalf("expected worker node to skip swarm node/service queries, got nodesCalls=%d servicesCalls=%d", nodesCalls, servicesCalls)
	}
	if len(got1.SwarmNodes) != 0 || len(got1.SwarmServices) != 0 || len(got2.SwarmNodes) != 0 {
		t.Fatalf("expected empty swarm slices on worker node, got %+v / %+v", got1, got2)
	}
}
