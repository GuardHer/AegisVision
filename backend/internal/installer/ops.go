package installer

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var serviceAliases = map[string]struct {
	fullName  string
	isSystemd bool
	envVar    string
	scalable  bool
}{
	"api":                        {"aegis-app_aegis-api", false, "AEGIS_API_REPLICAS", true},
	"aegis-api":                  {"aegis-app_aegis-api", false, "AEGIS_API_REPLICAS", true},
	"aegis-app_aegis-api":        {"aegis-app_aegis-api", false, "AEGIS_API_REPLICAS", true},
	"scheduler":                  {"aegis-app_aegis-scheduler", false, "AEGIS_SCHEDULER_REPLICAS", true},
	"aegis-scheduler":            {"aegis-app_aegis-scheduler", false, "AEGIS_SCHEDULER_REPLICAS", true},
	"aegis-app_aegis-scheduler":  {"aegis-app_aegis-scheduler", false, "AEGIS_SCHEDULER_REPLICAS", true},
	"ingest":                     {"aegis-app_aegis-ingest", false, "AEGIS_INGEST_REPLICAS", true},
	"aegis-ingest":               {"aegis-app_aegis-ingest", false, "AEGIS_INGEST_REPLICAS", true},
	"aegis-app_aegis-ingest":     {"aegis-app_aegis-ingest", false, "AEGIS_INGEST_REPLICAS", true},
	"ws":                         {"aegis-app_aegis-ws", false, "AEGIS_WS_REPLICAS", true},
	"aegis-ws":                   {"aegis-app_aegis-ws", false, "AEGIS_WS_REPLICAS", true},
	"aegis-app_aegis-ws":         {"aegis-app_aegis-ws", false, "AEGIS_WS_REPLICAS", true},
	"dispatcher":                 {"aegis-app_aegis-dispatcher", false, "AEGIS_DISPATCHER_REPLICAS", true},
	"aegis-dispatcher":           {"aegis-app_aegis-dispatcher", false, "AEGIS_DISPATCHER_REPLICAS", true},
	"aegis-app_aegis-dispatcher": {"aegis-app_aegis-dispatcher", false, "AEGIS_DISPATCHER_REPLICAS", true},
	"registry":                   {"aegis-app_registry", false, "", false},
	"aegis-app_registry":         {"aegis-app_registry", false, "", false},
	"postgres":                   {"aegis-infra_postgres", false, "", false},
	"pg":                         {"aegis-infra_postgres", false, "", false},
	"aegis-infra_postgres":       {"aegis-infra_postgres", false, "", false},
	"redis":                      {"aegis-infra_redis", false, "", false},
	"aegis-infra_redis":          {"aegis-infra_redis", false, "", false},
	"rabbitmq":                   {"aegis-infra_rabbitmq", false, "", false},
	"mq":                         {"aegis-infra_rabbitmq", false, "", false},
	"aegis-infra_rabbitmq":       {"aegis-infra_rabbitmq", false, "", false},
	"minio":                      {"aegis-infra_minio", false, "", false},
	"aegis-infra_minio":          {"aegis-infra_minio", false, "", false},
	"mediamtx":                   {"aegis-infra_mediamtx", false, "", false},
	"aegis-infra_mediamtx":       {"aegis-infra_mediamtx", false, "", false},
	"nginx":                      {"aegis-infra_nginx", false, "", false},
	"aegis-infra_nginx":          {"aegis-infra_nginx", false, "", false},
	"victorialogs":               {"aegis-infra_victorialogs", false, "", false},
	"vlogs":                      {"aegis-infra_victorialogs", false, "", false},
	"aegis-infra_victorialogs":   {"aegis-infra_victorialogs", false, "", false},
	"vector":                     {"aegis-infra_vector", false, "", false},
	"aegis-infra_vector":         {"aegis-infra_vector", false, "", false},
	"updater":                    {"aegis-updater", true, "", false},
	"aegis-updater":              {"aegis-updater", true, "", false},
}

// ResolveServiceName maps a short alias (e.g. "api", "pg", "updater") to a Swarm service or systemd unit.
func ResolveServiceName(alias string) (fullName string, isSystemd bool, err error) {
	key := strings.ToLower(strings.TrimSpace(alias))
	entry, ok := serviceAliases[key]
	if !ok {
		return "", false, fmt.Errorf("unknown service %q (supported: api, scheduler, ingest, ws, dispatcher, registry, postgres, redis, rabbitmq, minio, mediamtx, nginx, updater)", alias)
	}
	return entry.fullName, entry.isSystemd, nil
}

// RedactEnv returns a copy of kv with secret/password/token values masked.
func RedactEnv(kv map[string]string) map[string]string {
	out := make(map[string]string, len(kv))
	for k, v := range kv {
		upper := strings.ToUpper(k)
		if strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "TOKEN") {
			if strings.TrimSpace(v) != "" {
				out[k] = "***REDACTED***"
				continue
			}
		}
		out[k] = v
	}
	return out
}

// DoctorCheck represents one diagnostic check item.
type DoctorCheck struct {
	Name   string
	Status string // OK | WARN | FAIL
	Detail string
}

// DoctorReport aggregates all doctor checks.
type DoctorReport struct {
	Checks []DoctorCheck
}

// HasFailures reports whether any check failed.
func (r DoctorReport) HasFailures() bool {
	for _, c := range r.Checks {
		if c.Status == "FAIL" {
			return true
		}
	}
	return false
}

// Doctor inspects Docker, Swarm, daemon.json, registry:3, aegis-updater, peer updaters, and API /healthz.
func (e *Engine) Doctor(ctx context.Context, envPath string) DoctorReport {
	var report DoctorReport
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, DoctorCheck{Name: name, Status: status, Detail: detail})
		fmt.Fprintf(e.Out, "%-6s %-22s %s\n", "["+status+"]", name, detail)
	}

	// 1. Docker Engine
	if _, err := e.Runner.Run(ctx, nil, "docker", "info"); err != nil {
		add("docker-engine", "FAIL", err.Error())
	} else {
		add("docker-engine", "OK", "Docker Engine is responsive")
	}

	// 2. Swarm State
	state, err := e.Runner.Run(ctx, nil, "docker", "info", "--format", "{{.Swarm.LocalNodeState}}")
	if err != nil || strings.TrimSpace(state) != "active" {
		add("docker-swarm", "WARN", fmt.Sprintf("Swarm state=%q", strings.TrimSpace(state)))
	} else {
		nodes, _ := e.Runner.Run(ctx, nil, "docker", "node", "ls", "--format", "{{.Hostname}}({{.Status}})")
		add("docker-swarm", "OK", strings.ReplaceAll(strings.TrimSpace(nodes), "\n", ", "))
	}

	// 3. Swarm Services
	svcs, err := e.Runner.Run(ctx, nil, "docker", "service", "ls", "--format", "{{.Name}}={{.Replicas}}")
	if err == nil && strings.TrimSpace(svcs) != "" {
		unhealthy := []string{}
		total := 0
		for _, line := range strings.Split(strings.TrimSpace(svcs), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			total++
			_, rep, ok := strings.Cut(line, "=")
			if ok {
				run, des, ok2 := strings.Cut(rep, "/")
				if !ok2 || run != des || des == "0" {
					unhealthy = append(unhealthy, line)
				}
			}
		}
		if len(unhealthy) > 0 {
			add("swarm-services", "FAIL", fmt.Sprintf("%d/%d unhealthy: %s", len(unhealthy), total, strings.Join(unhealthy, ", ")))
		} else {
			add("swarm-services", "OK", fmt.Sprintf("all %d services converged", total))
		}
	}

	// 4. daemon.json insecure-registries
	if raw, err := os.ReadFile(e.DaemonJSONPath); err == nil {
		if strings.Contains(string(raw), "insecure-registries") {
			add("daemon.json", "OK", "insecure-registries configured")
		} else {
			add("daemon.json", "WARN", "no insecure-registries configured (OK for single-node; required for HA registry:3)")
		}
	} else {
		add("daemon.json", "WARN", e.DaemonJSONPath+" not found")
	}

	// 5. Host aegis-updater systemd
	if act, err := e.Runner.Run(ctx, nil, "systemctl", "is-active", "aegis-updater"); err == nil && strings.TrimSpace(act) == "active" {
		add("aegis-updater", "OK", "systemd service active")
	} else {
		add("aegis-updater", "WARN", "systemd service not active")
	}

	// 6. Optional live HTTP probes from .env
	if envPath != "" {
		if raw, err := os.ReadFile(envPath); err == nil {
			env := ParseEnvFile(string(raw))
			client := &http.Client{Timeout: 3 * time.Second}

			if port := env["NGINX_HTTP_PORT"]; port != "" {
				probeURL := fmt.Sprintf("http://127.0.0.1:%s/healthz", port)
				if resp, err := client.Get(probeURL); err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						add("api-healthz", "OK", probeURL+" -> 200 OK")
					} else {
						add("api-healthz", "FAIL", fmt.Sprintf("%s -> HTTP %d", probeURL, resp.StatusCode))
					}
				} else {
					add("api-healthz", "FAIL", err.Error())
				}
			}

			if reg := strings.TrimSuffix(env["AEGIS_REGISTRY"], "/"); reg != "" {
				regURL := fmt.Sprintf("http://%s/v2/", reg)
				if resp, err := client.Get(regURL); err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						add("internal-registry", "OK", regURL+" -> 200 OK")
					} else {
						add("internal-registry", "FAIL", fmt.Sprintf("%s -> HTTP %d", regURL, resp.StatusCode))
					}
				} else {
					add("internal-registry", "FAIL", err.Error())
				}
			}

			if peers := strings.TrimSpace(env["AEGIS_PEER_UPDATER_URLS"]); peers != "" {
				for _, peer := range strings.Split(peers, ",") {
					peer = strings.TrimRight(strings.TrimSpace(peer), "/")
					if peer == "" {
						continue
					}
					if resp, err := client.Get(peer + "/healthz"); err == nil {
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							add("peer-updater", "OK", peer+"/healthz -> 200 OK")
						} else {
							add("peer-updater", "WARN", fmt.Sprintf("%s/healthz -> HTTP %d", peer, resp.StatusCode))
						}
					} else {
						add("peer-updater", "WARN", fmt.Sprintf("%s unreachable: %v", peer, err))
					}
				}
			}
		}
	}

	return report
}

// ServiceLogs fetches or tails logs for a Swarm service or aegis-updater.
func (e *Engine) ServiceLogs(ctx context.Context, alias string, tail int, follow bool) error {
	full, isSys, err := ResolveServiceName(alias)
	if err != nil {
		return err
	}
	if tail <= 0 {
		tail = 100
	}
	if isSys {
		args := []string{"-u", full, "-n", strconv.Itoa(tail), "--no-pager"}
		if follow {
			args = append(args, "-f")
		}
		_, err = e.Runner.Run(ctx, nil, "journalctl", args...)
		return err
	}
	args := []string{"service", "logs", "--tail", strconv.Itoa(tail), "--timestamps"}
	if follow {
		args = append(args, "-f")
	}
	args = append(args, full)
	_, err = e.Runner.Run(ctx, nil, "docker", args...)
	return err
}

// RestartService performs a zero-downtime rolling force-update for a Swarm service or restarts aegis-updater.
func (e *Engine) RestartService(ctx context.Context, alias string) error {
	full, isSys, err := ResolveServiceName(alias)
	if err != nil {
		return err
	}
	if isSys {
		fmt.Fprintf(e.Out, "Restarting systemd unit %s...\n", full)
		_, err = e.Runner.Run(ctx, nil, "systemctl", "restart", full)
		return err
	}
	fmt.Fprintf(e.Out, "Rolling restart for Swarm service %s...\n", full)
	_, err = e.Runner.Run(ctx, nil, "docker", "service", "update", "--force", full)
	return err
}

// Scale updates replica counts for stateless Go services and persists them in .env.
func (e *Engine) Scale(ctx context.Context, envPath string, specs []string) error {
	if len(specs) == 0 {
		return fmt.Errorf("specify at least one target, e.g. api=3 ingest=2")
	}
	type target struct {
		fullName string
		envVar   string
		replicas int
	}
	var targets []target
	for _, spec := range specs {
		svc, numStr, ok := strings.Cut(spec, "=")
		if !ok {
			return fmt.Errorf("invalid scale spec %q (expected <service>=<replicas>, e.g. api=3)", spec)
		}
		entry, ok := serviceAliases[strings.ToLower(strings.TrimSpace(svc))]
		if !ok {
			return fmt.Errorf("unknown service %q", svc)
		}
		if !entry.scalable {
			return fmt.Errorf("service %q is stateful/singleton and cannot be horizontally scaled via aegisctl scale", svc)
		}
		n, err := strconv.Atoi(strings.TrimSpace(numStr))
		if err != nil || n < 1 || n > 20 {
			return fmt.Errorf("invalid replica count %q for %s (must be 1..20)", numStr, svc)
		}
		targets = append(targets, target{fullName: entry.fullName, envVar: entry.envVar, replicas: n})
	}

	var envMap map[string]string
	if envPath != "" {
		if raw, err := os.ReadFile(envPath); err == nil {
			envMap = ParseEnvFile(string(raw))
		}
	}

	for _, t := range targets {
		arg := fmt.Sprintf("%s=%d", t.fullName, t.replicas)
		fmt.Fprintf(e.Out, "Scaling %s...\n", arg)
		if _, err := e.Runner.Run(ctx, nil, "docker", "service", "scale", arg); err != nil {
			return fmt.Errorf("docker service scale %s: %w", arg, err)
		}
		if envMap != nil && t.envVar != "" {
			envMap[t.envVar] = strconv.Itoa(t.replicas)
		}
	}

	if envMap != nil && envPath != "" {
		if err := os.WriteFile(envPath, []byte(RenderEnvFile(envMap)), 0o600); err != nil {
			return fmt.Errorf("persist replica counts to %s: %w", envPath, err)
		}
		fmt.Fprintf(e.Out, "Persisted replica counts to %s.\n", envPath)
	}
	return nil
}

// PrintJoinTokens prints ready-to-copy commands for joining a new HA platform worker or compute node.
func (e *Engine) PrintJoinTokens(ctx context.Context, envPath string) error {
	raw, err := os.ReadFile(envPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", envPath, err)
	}
	env := ParseEnvFile(string(raw))
	ip := env["MEDIAMTX_WEBRTC_ADDITIONAL_HOST"]
	if ip == "" {
		ip = "<MANAGER_IP>"
	}
	regPort := env["AEGIS_REGISTRY_PORT"]
	if regPort == "" {
		regPort = "5000"
	}
	swarmToken, err := e.Runner.Run(ctx, nil, "docker", "swarm", "join-token", "-q", "worker")
	if err != nil {
		return fmt.Errorf("query swarm worker join-token: %w", err)
	}

	fmt.Fprintf(e.Out, "=== 1. Add a Platform HA Worker Server ===\n")
	fmt.Fprintf(e.Out, "Copy the platform installer to the new server and run:\n")
	fmt.Fprintf(e.Out, "  sudo ./bin/aegisctl join --manager-ip %s --join-token %s --updater-token %s --registry-port %s\n\n",
		ip, strings.TrimSpace(swarmToken), env["AEGIS_UPDATER_TOKEN"], regPort)

	fmt.Fprintf(e.Out, "=== 2. Add a Compute Node (CPU / GPU) ===\n")
	fmt.Fprintf(e.Out, "Copy aegisvision-agent-<ver>-<cpu|gpu>.tar.gz to the compute node and run:\n")
	fmt.Fprintf(e.Out, "  sudo ./install-agent.sh --platform-ip %s --agent-token %s --node-id <NODE_ID>\n",
		ip, env["AEGIS_AGENT_TOKEN"])
	return nil
}

// BackupPostgres dumps the PostgreSQL database to a gzipped SQL file in backupDir.
func (e *Engine) BackupPostgres(ctx context.Context, envPath, outFile string) (string, error) {
	raw, err := os.ReadFile(envPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", envPath, err)
	}
	env := ParseEnvFile(string(raw))
	pgUser := env["POSTGRES_USER"]
	if pgUser == "" {
		pgUser = "aegis"
	}
	pgDB := env["POSTGRES_DB"]
	if pgDB == "" {
		pgDB = "aegisvision"
	}
	backupDir := env["AEGIS_BACKUP_DIR"]
	if backupDir == "" {
		backupDir = "/opt/aegis/backups"
	}
	if outFile == "" {
		if err := os.MkdirAll(backupDir, 0o755); err != nil {
			return "", err
		}
		outFile = filepath.Join(backupDir, fmt.Sprintf("pg-manual-%s.sql.gz", time.Now().Format("20060102-150405")))
	}

	cid, err := e.Runner.Run(ctx, nil, "docker", "ps", "-q", "--filter", "name=aegis-infra_postgres")
	if err != nil || strings.TrimSpace(cid) == "" {
		return "", fmt.Errorf("local aegis-infra_postgres container not found (run backup on the node hosting PostgreSQL)")
	}
	cid = strings.Split(strings.TrimSpace(cid), "\n")[0]

	cmdStr := fmt.Sprintf("docker exec %s pg_dump -U %s %s | gzip -c > %s", cid, pgUser, pgDB, outFile)
	if _, err := e.Runner.Run(ctx, nil, "bash", "-c", cmdStr); err != nil {
		return "", fmt.Errorf("pg_dump failed: %w", err)
	}
	fmt.Fprintf(e.Out, "PostgreSQL backup saved to %s\n", outFile)
	return outFile, nil
}

// RestorePostgres restores a gzipped SQL dump into the local aegis-infra_postgres container.
func (e *Engine) RestorePostgres(ctx context.Context, envPath, backupFile string) error {
	if _, err := os.Stat(backupFile); err != nil {
		return fmt.Errorf("backup file %s not found: %w", backupFile, err)
	}
	raw, err := os.ReadFile(envPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", envPath, err)
	}
	env := ParseEnvFile(string(raw))
	pgUser := env["POSTGRES_USER"]
	if pgUser == "" {
		pgUser = "aegis"
	}
	pgDB := env["POSTGRES_DB"]
	if pgDB == "" {
		pgDB = "aegisvision"
	}

	cid, err := e.Runner.Run(ctx, nil, "docker", "ps", "-q", "--filter", "name=aegis-infra_postgres")
	if err != nil || strings.TrimSpace(cid) == "" {
		return fmt.Errorf("local aegis-infra_postgres container not found")
	}
	cid = strings.Split(strings.TrimSpace(cid), "\n")[0]

	cmdStr := fmt.Sprintf("gunzip -c %s | docker exec -i %s psql -U %s -d %s", backupFile, cid, pgUser, pgDB)
	if _, err := e.Runner.Run(ctx, nil, "bash", "-c", cmdStr); err != nil {
		return fmt.Errorf("restore failed: %w", err)
	}
	fmt.Fprintf(e.Out, "PostgreSQL restored successfully from %s\n", backupFile)
	return nil
}

// CollectDiag gathers redacted configs, Swarm state, and recent service logs into a .tar.gz bundle.
func (e *Engine) CollectDiag(ctx context.Context, envPath, outTar string, tail int) error {
	if tail <= 0 {
		tail = 300
	}
	if outTar == "" {
		outTar = fmt.Sprintf("aegisvision-diag-%s.tar.gz", time.Now().Format("20060102-150405"))
	}
	if err := os.MkdirAll(filepath.Dir(outTar), 0o755); err != nil && filepath.Dir(outTar) != "." {
		return err
	}

	f, err := os.Create(outTar)
	if err != nil {
		return fmt.Errorf("create diag archive %s: %w", outTar, err)
	}
	defer f.Close()

	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	addFile := func(name, content string) error {
		b := []byte(content)
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o644,
			Size:    int64(len(b)),
			ModTime: time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}

	if envPath != "" {
		if raw, err := os.ReadFile(envPath); err == nil {
			redacted := RenderEnvFile(RedactEnv(ParseEnvFile(string(raw))))
			if err := addFile("env.redacted.txt", redacted); err != nil {
				return err
			}
		}
	}
	if raw, err := os.ReadFile("/opt/aegis/deploy/cluster.yaml"); err == nil {
		_ = addFile("cluster.yaml", string(raw))
	}

	snapshots := []struct {
		file string
		cmd  string
		args []string
	}{
		{"swarm-nodes.txt", "docker", []string{"node", "ls"}},
		{"swarm-services.txt", "docker", []string{"service", "ls"}},
		{"stack-app-ps.txt", "docker", []string{"stack", "ps", "aegis-app", "--no-trunc"}},
		{"stack-infra-ps.txt", "docker", []string{"stack", "ps", "aegis-infra", "--no-trunc"}},
		{"updater-journal.txt", "journalctl", []string{"-u", "aegis-updater", "-n", strconv.Itoa(tail), "--no-pager"}},
		{"disk-usage.txt", "df", []string{"-h"}},
		{"memory-usage.txt", "free", []string{"-h"}},
	}
	for _, s := range snapshots {
		out, _ := e.Runner.Run(ctx, nil, s.cmd, s.args...)
		if err := addFile(s.file, out+"\n"); err != nil {
			return err
		}
	}

	for _, svc := range []string{"aegis-app_aegis-api", "aegis-app_aegis-scheduler", "aegis-app_aegis-ingest", "aegis-app_aegis-ws", "aegis-app_aegis-dispatcher", "aegis-infra_mediamtx", "aegis-infra_nginx"} {
		out, _ := e.Runner.Run(ctx, nil, "docker", "service", "logs", "--tail", strconv.Itoa(tail), svc)
		if strings.TrimSpace(out) != "" {
			_ = addFile("logs/"+svc+".log", out+"\n")
		}
	}

	fmt.Fprintf(e.Out, "Offline diagnostic bundle saved to %s\n", outTar)
	return nil
}
