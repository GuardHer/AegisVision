package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HostMetrics captures real-time host resource usage on a platform server.
type HostMetrics struct {
	Hostname         string  `json:"hostname"`
	CPUCores         int     `json:"cpu_cores"`
	CPUUsagePercent  float64 `json:"cpu_usage_percent"`
	MemTotalMB       int64   `json:"mem_total_mb"`
	MemUsedMB        int64   `json:"mem_used_mb"`
	MemUsagePercent  float64 `json:"mem_usage_percent"`
	DiskTotalGB      float64 `json:"disk_total_gb"`
	DiskUsedGB       float64 `json:"disk_used_gb"`
	DiskUsagePercent float64 `json:"disk_usage_percent"`
	UptimeSeconds    int64   `json:"uptime_seconds"`
	LoadAvg1m        float64 `json:"load_avg_1m"`
}

// SwarmNodeStatus represents one Docker Swarm platform server.
type SwarmNodeStatus struct {
	ID            string            `json:"id"`
	Hostname      string            `json:"hostname"`
	Addr          string            `json:"addr"`
	Role          string            `json:"role"`
	ManagerStatus string            `json:"manager_status,omitempty"`
	IsLeader      bool              `json:"is_leader"`
	Status        string            `json:"status"`
	Availability  string            `json:"availability"`
	EngineVersion string            `json:"engine_version,omitempty"`
	CPUCores      int               `json:"cpu_cores"`
	MemoryMB      int64             `json:"memory_mb"`
	Labels        map[string]string `json:"labels,omitempty"`
	HostMetrics   *HostMetrics      `json:"host_metrics,omitempty"`
}

// SwarmServiceStatus represents one Docker Swarm service and its replica health.
type SwarmServiceStatus struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Stack           string `json:"stack"`
	Mode            string `json:"mode"`
	ReplicasRunning int    `json:"replicas_running"`
	ReplicasDesired int    `json:"replicas_desired"`
	Image           string `json:"image"`
	Healthy         bool   `json:"healthy"`
}

// ClusterStatus is returned by GET /internal/updater/cluster-status.
type ClusterStatus struct {
	CollectedAt   time.Time            `json:"collected_at"`
	Host          HostMetrics          `json:"host"`
	SwarmNodes    []SwarmNodeStatus    `json:"swarm_nodes"`
	SwarmServices []SwarmServiceStatus `json:"swarm_services"`
}

const (
	defaultTelemetryCacheTTL = 15 * time.Second
	defaultSwarmRoleCacheTTL = 60 * time.Second
)

// StartTelemetryLoop warms up and periodically refreshes cached host & cluster telemetry in the background.
// The loop stops cleanly when ctx is canceled.
func (s *Service) StartTelemetryLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	go func() {
		s.refreshTelemetrySnapshot(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.refreshTelemetrySnapshot(ctx)
			}
		}
	}()
}

func (s *Service) refreshTelemetrySnapshot(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	cs := s.CollectClusterStatus(ctx)
	now := time.Now()
	hostCopy := cs.Host

	s.telemetryMu.Lock()
	s.cachedCluster = &cs
	s.cachedHost = &hostCopy
	s.cachedHostAt = now
	s.telemetryMu.Unlock()
}

// GetClusterStatus returns the latest cached cluster telemetry snapshot when fresh,
// falling back to an on-demand collection on cold start.
func (s *Service) GetClusterStatus(ctx context.Context) ClusterStatus {
	s.telemetryMu.RLock()
	if s.cachedCluster != nil && time.Since(s.cachedCluster.CollectedAt) < defaultTelemetryCacheTTL {
		snap := cloneClusterStatus(*s.cachedCluster)
		s.telemetryMu.RUnlock()
		return snap
	}
	s.telemetryMu.RUnlock()

	cs := s.CollectClusterStatus(ctx)
	now := time.Now()
	hostCopy := cs.Host
	s.telemetryMu.Lock()
	s.cachedCluster = &cs
	s.cachedHost = &hostCopy
	s.cachedHostAt = now
	s.telemetryMu.Unlock()
	return cloneClusterStatus(cs)
}

// GetHostMetrics returns the latest cached host metrics when fresh,
// falling back to an on-demand collection on cold start.
func (s *Service) GetHostMetrics() HostMetrics {
	s.telemetryMu.RLock()
	if s.cachedHost != nil && time.Since(s.cachedHostAt) < defaultTelemetryCacheTTL {
		m := *s.cachedHost
		s.telemetryMu.RUnlock()
		return m
	}
	s.telemetryMu.RUnlock()

	m := collectHostMetrics()
	now := time.Now()
	s.telemetryMu.Lock()
	copyM := m
	s.cachedHost = &copyM
	s.cachedHostAt = now
	s.telemetryMu.Unlock()
	return m
}

func cloneClusterStatus(in ClusterStatus) ClusterStatus {
	out := in
	if in.SwarmNodes != nil {
		out.SwarmNodes = make([]SwarmNodeStatus, len(in.SwarmNodes))
		for i, n := range in.SwarmNodes {
			if n.HostMetrics != nil {
				m := *n.HostMetrics
				n.HostMetrics = &m
			}
			out.SwarmNodes[i] = n
		}
	}
	if in.SwarmServices != nil {
		out.SwarmServices = make([]SwarmServiceStatus, len(in.SwarmServices))
		copy(out.SwarmServices, in.SwarmServices)
	}
	return out
}

// CollectClusterStatus gathers local host metrics, Docker Swarm nodes & services, and optional peer host metrics concurrently.
func (s *Service) CollectClusterStatus(ctx context.Context) ClusterStatus {
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	isManager := s.isSwarmManager(probeCtx)

	var (
		host     HostMetrics
		nodes    = []SwarmNodeStatus{}
		services = []SwarmServiceStatus{}
		peers    []HostMetrics
		wg       sync.WaitGroup
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		host = collectHostMetrics()
	}()
	if isManager {
		wg.Add(3)
		go func() {
			defer wg.Done()
			if s.swarmNodesInspector != nil {
				nodes = s.swarmNodesInspector(probeCtx)
			} else {
				nodes = s.inspectSwarmNodes(probeCtx)
			}
		}()
		go func() {
			defer wg.Done()
			if s.swarmServicesLister != nil {
				services = s.swarmServicesLister(probeCtx)
			} else {
				services = s.listSwarmServices(probeCtx)
			}
		}()
		go func() {
			defer wg.Done()
			peers = s.collectPeerHostMetrics(probeCtx)
		}()
	}
	wg.Wait()

	metricsByHost := map[string]HostMetrics{}
	if host.Hostname != "" {
		metricsByHost[strings.ToLower(host.Hostname)] = host
	}
	for _, peer := range peers {
		if peer.Hostname != "" {
			metricsByHost[strings.ToLower(peer.Hostname)] = peer
		}
	}

	for i := range nodes {
		if m, ok := metricsByHost[strings.ToLower(nodes[i].Hostname)]; ok {
			copyM := m
			nodes[i].HostMetrics = &copyM
		}
	}

	return ClusterStatus{
		CollectedAt:   time.Now().UTC(),
		Host:          host,
		SwarmNodes:    nodes,
		SwarmServices: services,
	}
}

func (s *Service) collectPeerHostMetrics(ctx context.Context) []HostMetrics {
	if len(s.cfg.PeerUpdaterURLs) == 0 {
		return nil
	}
	client := &http.Client{Timeout: 3 * time.Second}
	var (
		mu  sync.Mutex
		out []HostMetrics
		wg  sync.WaitGroup
	)
	for _, rawURL := range s.cfg.PeerUpdaterURLs {
		base := strings.TrimRight(strings.TrimSpace(rawURL), "/")
		if base == "" {
			continue
		}
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target+"/internal/updater/host-metrics", nil)
			if err != nil {
				return
			}
			req.Header.Set("X-Updater-Token", s.cfg.Token)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var m HostMetrics
			if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
				return
			}
			mu.Lock()
			out = append(out, m)
			mu.Unlock()
		}(base)
	}
	wg.Wait()
	return out
}

func (s *Service) isSwarmManager(ctx context.Context) bool {
	s.telemetryMu.RLock()
	if s.swarmRoleKnown && time.Since(s.swarmRoleCheckedAt) < defaultSwarmRoleCacheTTL {
		isMgr := s.swarmIsManager
		s.telemetryMu.RUnlock()
		return isMgr
	}
	s.telemetryMu.RUnlock()

	probe := s.swarmManagerProbe
	if probe == nil {
		probe = defaultSwarmManagerProbe
	}
	isMgr := probe(ctx)

	s.telemetryMu.Lock()
	s.swarmRoleKnown = true
	s.swarmIsManager = isMgr
	s.swarmRoleCheckedAt = time.Now()
	s.telemetryMu.Unlock()
	return isMgr
}

func defaultSwarmManagerProbe(ctx context.Context) bool {
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.Swarm.ControlAvailable}}").Output()
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "true")
}

func (s *Service) inspectSwarmNodes(ctx context.Context) []SwarmNodeStatus {
	idOut, err := exec.CommandContext(ctx, "docker", "node", "ls", "-q").Output()
	if err != nil {
		return []SwarmNodeStatus{}
	}
	ids := strings.Fields(string(idOut))
	if len(ids) == 0 {
		return []SwarmNodeStatus{}
	}
	args := append([]string{"node", "inspect"}, ids...)
	raw, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return []SwarmNodeStatus{}
	}
	nodes, err := ParseSwarmNodes(raw)
	if err != nil {
		return []SwarmNodeStatus{}
	}
	return nodes
}

func (s *Service) listSwarmServices(ctx context.Context) []SwarmServiceStatus {
	raw, err := exec.CommandContext(ctx, "docker", "service", "ls", "--format", "{{json .}}").Output()
	if err != nil {
		return []SwarmServiceStatus{}
	}
	svcs, err := ParseSwarmServices(raw)
	if err != nil {
		return []SwarmServiceStatus{}
	}
	return svcs
}

type dockerNodeInspectItem struct {
	ID   string `json:"ID"`
	Spec struct {
		Role         string            `json:"Role"`
		Availability string            `json:"Availability"`
		Labels       map[string]string `json:"Labels"`
	} `json:"Spec"`
	Description struct {
		Hostname  string `json:"Hostname"`
		Resources struct {
			NanoCPUs    int64 `json:"NanoCPUs"`
			MemoryBytes int64 `json:"MemoryBytes"`
		} `json:"Resources"`
		Engine struct {
			EngineVersion string `json:"EngineVersion"`
		} `json:"Engine"`
	} `json:"Description"`
	Status struct {
		State string `json:"State"`
		Addr  string `json:"Addr"`
	} `json:"Status"`
	ManagerStatus *struct {
		Leader       bool   `json:"Leader"`
		Reachability string `json:"Reachability"`
	} `json:"ManagerStatus"`
}

// ParseSwarmNodes decodes `docker node inspect` JSON array output into SwarmNodeStatus slices.
func ParseSwarmNodes(raw []byte) ([]SwarmNodeStatus, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []SwarmNodeStatus{}, nil
	}
	var items []dockerNodeInspectItem
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	out := make([]SwarmNodeStatus, 0, len(items))
	for _, it := range items {
		node := SwarmNodeStatus{
			ID:            it.ID,
			Hostname:      it.Description.Hostname,
			Addr:          it.Status.Addr,
			Role:          it.Spec.Role,
			Status:        strings.ToLower(strings.TrimSpace(it.Status.State)),
			Availability:  strings.ToLower(strings.TrimSpace(it.Spec.Availability)),
			EngineVersion: it.Description.Engine.EngineVersion,
			CPUCores:      int(it.Description.Resources.NanoCPUs / 1_000_000_000),
			MemoryMB:      it.Description.Resources.MemoryBytes / (1024 * 1024),
			Labels:        it.Spec.Labels,
		}
		if it.ManagerStatus != nil {
			node.IsLeader = it.ManagerStatus.Leader
			if it.ManagerStatus.Leader {
				node.ManagerStatus = "leader"
			} else {
				node.ManagerStatus = strings.ToLower(strings.TrimSpace(it.ManagerStatus.Reachability))
			}
		}
		out = append(out, node)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsLeader != out[j].IsLeader {
			return out[i].IsLeader
		}
		return out[i].Hostname < out[j].Hostname
	})
	return out, nil
}

type dockerServiceLSLine struct {
	ID       string `json:"ID"`
	Name     string `json:"Name"`
	Mode     string `json:"Mode"`
	Replicas string `json:"Replicas"`
	Image    string `json:"Image"`
}

// ParseSwarmServices decodes newline-delimited `docker service ls --format "{{json .}}"` output.
func ParseSwarmServices(raw []byte) ([]SwarmServiceStatus, error) {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	out := make([]SwarmServiceStatus, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item dockerServiceLSLine
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, err
		}
		running, desired := parseReplicaPair(item.Replicas)
		stack := "other"
		if idx := strings.Index(item.Name, "_"); idx > 0 {
			stack = item.Name[:idx]
		}
		out = append(out, SwarmServiceStatus{
			ID:              item.ID,
			Name:            item.Name,
			Stack:           stack,
			Mode:            item.Mode,
			ReplicasRunning: running,
			ReplicasDesired: desired,
			Image:           item.Image,
			Healthy:         desired > 0 && running == desired,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Stack != out[j].Stack {
			return out[i].Stack < out[j].Stack
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func parseReplicaPair(spec string) (int, int) {
	// Handles "2/2" and "2/2 (max 1 per node)"
	first := strings.Fields(strings.TrimSpace(spec))
	if len(first) == 0 {
		return 0, 0
	}
	parts := strings.Split(first[0], "/")
	if len(parts) != 2 {
		return 0, 0
	}
	running, err1 := strconv.Atoi(parts[0])
	desired, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return running, desired
}
