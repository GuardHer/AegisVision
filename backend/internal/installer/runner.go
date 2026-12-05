package installer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// InfraImages lists the base infrastructure images shipped in infra-images.tar.gz.
var InfraImages = []string{
	"nginx:1.27-alpine",
	"postgres:16-alpine",
	"redis:7-alpine",
	"rabbitmq:3.13-management-alpine",
	"minio/minio:RELEASE.2025-04-22T22-12-26Z",
	"minio/mc:RELEASE.2025-04-16T18-13-26Z",
	"bluenviron/mediamtx:1.12.2",
	"victoriametrics/victoria-logs:v1.23.0-victorialogs",
	"timberio/vector:0.46.1-alpine",
	"registry:3",
}

// CmdRunner abstracts OS command execution for unit testing.
type CmdRunner interface {
	Run(ctx context.Context, env []string, name string, args ...string) (string, error)
}

// ExecRunner executes real system commands.
type ExecRunner struct {
	StreamOut io.Writer
}

func (r *ExecRunner) Run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var buf bytes.Buffer
	if r.StreamOut != nil {
		cmd.Stdout = io.MultiWriter(&buf, r.StreamOut)
		cmd.Stderr = io.MultiWriter(&buf, r.StreamOut)
	} else {
		cmd.Stdout = &buf
		cmd.Stderr = &buf
	}
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}

// Engine orchestrates offline installation, join, deploy, status, and uninstall.
type Engine struct {
	Runner          CmdRunner
	Out             io.Writer
	DaemonJSONPath  string
	UpdaterUnitPath string
	UpdaterBinDst   string
	SkipSystemd     bool
}

// NewEngine constructs an Engine with standard Linux system paths.
func NewEngine(runner CmdRunner, out io.Writer) *Engine {
	if out == nil {
		out = io.Discard
	}
	return &Engine{
		Runner:          runner,
		Out:             out,
		DaemonJSONPath:  "/etc/docker/daemon.json",
		UpdaterUnitPath: "/etc/systemd/system/aegis-updater.service",
		UpdaterBinDst:   "/usr/local/bin/aegis-updater",
	}
}

// InitOptions configures Engine.Init.
type InitOptions struct {
	Config      ClusterConfig
	BundleDir   string
	DeferStacks bool
}

// JoinOptions configures Engine.Join for HA worker nodes.
type JoinOptions struct {
	ManagerIP    string
	JoinToken    string
	UpdaterToken string
	RegistryPort int
	UpdaterPort  int
	BundleDir    string
}

// AgentInstallOptions configures Engine.AgentInstall for compute nodes.
type AgentInstallOptions struct {
	PlatformIP  string
	AgentToken  string
	NodeID      string
	Variant     string
	InstallDir  string
	BundleDir   string
	UpdaterPort int
}

// Preflight verifies that Docker Engine is installed and responsive.
func (e *Engine) Preflight(ctx context.Context) error {
	if _, err := e.Runner.Run(ctx, nil, "docker", "info"); err != nil {
		return fmt.Errorf("docker preflight failed (ensure Docker Engine is installed and running): %w", err)
	}
	return nil
}

// Init performs first-time platform installation (single-node or HA primary).
func (e *Engine) Init(ctx context.Context, opts InitOptions) error {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := e.Preflight(ctx); err != nil {
		return err
	}

	// 1. Create standard /opt/aegis directories
	for _, sub := range []string{"deploy", "bundles", "state", "web", "backups", "agent-upgrades"} {
		dir := filepath.Join(cfg.InstallDir, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	_ = os.Chmod(filepath.Join(cfg.InstallDir, "agent-upgrades"), 0o1777)

	// 2. Copy deploy/ manifests & scripts from bundle if present
	bundleDeploy := filepath.Join(opts.BundleDir, "deploy")
	if info, err := os.Stat(bundleDeploy); err == nil && info.IsDir() {
		if err := copyDir(bundleDeploy, filepath.Join(cfg.InstallDir, "deploy")); err != nil {
			return fmt.Errorf("copy deploy directory: %w", err)
		}
	}

	// 3. Load existing .env (if any) and generate idempotent production .env
	swarmDir := filepath.Join(cfg.InstallDir, "deploy", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		return fmt.Errorf("create swarm dir: %w", err)
	}
	envPath := filepath.Join(swarmDir, ".env")
	var existingEnv map[string]string
	if raw, err := os.ReadFile(envPath); err == nil {
		existingEnv = ParseEnvFile(string(raw))
	}
	envMap, err := GenerateEnv(cfg, existingEnv)
	if err != nil {
		return err
	}
	if err := os.WriteFile(envPath, []byte(RenderEnvFile(envMap)), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", envPath, err)
	}

	// Save cluster.yaml for subsequent `aegisctl deploy`
	if cfgRaw, err := yaml.Marshal(&cfg); err == nil {
		_ = os.WriteFile(filepath.Join(cfg.InstallDir, "deploy", "cluster.yaml"), cfgRaw, 0o600)
	}

	// 4. For HA primary, configure insecure-registries in daemon.json
	regAddr := fmt.Sprintf("%s:%d", cfg.AdvertiseIP, cfg.RegistryPort)
	if cfg.Mode == ModeHAPrimary {
		if err := e.configureInsecureRegistry(ctx, regAddr); err != nil {
			return err
		}
	}

	// 5. Initialize Docker Swarm & attachable overlay network
	swarmState, _ := e.Runner.Run(ctx, nil, "docker", "info", "--format", "{{.Swarm.LocalNodeState}}")
	if strings.TrimSpace(swarmState) != "active" {
		args := []string{"swarm", "init"}
		if strings.TrimSpace(cfg.AdvertiseIP) != "" {
			args = append(args, "--advertise-addr", cfg.AdvertiseIP)
		}
		if _, err := e.Runner.Run(ctx, nil, "docker", args...); err != nil {
			return fmt.Errorf("docker swarm init: %w", err)
		}
	}
	_, _ = e.Runner.Run(ctx, nil, "docker", "network", "create", "--driver", "overlay", "--attachable", "aegis-swarm-net")

	// 6. Load infra images from bundle
	infraTar := filepath.Join(opts.BundleDir, "bundles", "infra-images.tar.gz")
	if _, err := os.Stat(infraTar); err == nil {
		fmt.Fprintf(e.Out, "Loading infrastructure images from %s...\n", infraTar)
		if _, err := e.Runner.Run(ctx, nil, "docker", "load", "-i", infraTar); err != nil {
			return fmt.Errorf("docker load infra images: %w", err)
		}
	}

	// 7. Install host aegis-updater systemd service
	if err := e.installUpdater(ctx, opts.BundleDir, cfg.InstallDir, envPath, envMap["AEGIS_UPDATER_TOKEN"], cfg.UpdaterPort, envMap["AEGIS_PEER_UPDATER_URLS"]); err != nil {
		return err
	}

	// 8. Copy embedded upgrade bundle into /opt/aegis/bundles/
	upgradeBundle, err := findUpgradeBundle(filepath.Join(opts.BundleDir, "bundles"), cfg.Version)
	if err != nil {
		return err
	}
	if upgradeBundle != "" {
		dst := filepath.Join(cfg.InstallDir, "bundles", filepath.Base(upgradeBundle))
		if err := copyFile(upgradeBundle, dst, 0o644); err != nil {
			return fmt.Errorf("stage upgrade bundle: %w", err)
		}
		upgradeBundle = dst
	}

	// 9. In HA mode, bootstrap registry:3 and push all base infra images so workers can pull them
	if cfg.Mode == ModeHAPrimary {
		if err := e.bootstrapRegistryAndPushInfra(ctx, regAddr, cfg.RegistryPort); err != nil {
			return err
		}
	}

	if opts.DeferStacks {
		token, _ := e.Runner.Run(ctx, nil, "docker", "swarm", "join-token", "-q", "worker")
		fmt.Fprintf(e.Out, "\n=== HA Primary Bootstrap Complete (Stacks Deferred) ===\n")
		fmt.Fprintf(e.Out, "1. On each worker server (e.g. VM2), run:\n")
		fmt.Fprintf(e.Out, "   sudo ./bin/aegisctl join --manager-ip %s --join-token %s --updater-token %s --registry-port %d\n",
			cfg.AdvertiseIP, strings.TrimSpace(token), envMap["AEGIS_UPDATER_TOKEN"], cfg.RegistryPort)
		fmt.Fprintf(e.Out, "2. Edit %s/deploy/cluster.yaml to assign infra services (e.g. minio/mediamtx -> worker) & peer_updaters.\n", cfg.InstallDir)
		fmt.Fprintf(e.Out, "3. Run: sudo aegisctl deploy --config %s/deploy/cluster.yaml\n", cfg.InstallDir)
		return nil
	}

	// 10. Deploy infra + app stacks immediately
	if err := e.DeployStacks(ctx, cfg, envMap, upgradeBundle); err != nil {
		return err
	}

	fmt.Fprintf(e.Out, "\n=== AegisVision Installation Complete ===\n")
	fmt.Fprintf(e.Out, "Web UI:    %s\n", envMap["AEGIS_PUBLIC_BASE_URL"])
	fmt.Fprintf(e.Out, "Admin:     admin / %s\n", envMap["AEGIS_INIT_ADMIN_PASSWORD"])
	fmt.Fprintf(e.Out, "Config:    %s\n", envPath)
	if cfg.Mode == ModeHAPrimary {
		token, _ := e.Runner.Run(ctx, nil, "docker", "swarm", "join-token", "-q", "worker")
		fmt.Fprintf(e.Out, "\nTo add another platform server (HA Worker), copy this installer and run:\n")
		fmt.Fprintf(e.Out, "  sudo ./bin/aegisctl join --manager-ip %s --join-token %s --updater-token %s --registry-port %d\n",
			cfg.AdvertiseIP, strings.TrimSpace(token), envMap["AEGIS_UPDATER_TOKEN"], cfg.RegistryPort)
	}
	return nil
}

// DeployStacks deploys aegis-infra (with optional placement override) and rolls out aegis-app.
func (e *Engine) DeployStacks(ctx context.Context, cfg ClusterConfig, envMap map[string]string, upgradeBundle string) error {
	swarmDir := filepath.Join(cfg.InstallDir, "deploy", "swarm")
	envList := mapToEnvSlice(envMap)

	// Refresh aegis-updater peer URLs if updated in cluster.yaml
	if envMap["AEGIS_PEER_UPDATER_URLS"] != "" && !e.SkipSystemd {
		_ = e.installUpdater(ctx, "", cfg.InstallDir, filepath.Join(swarmDir, ".env"), envMap["AEGIS_UPDATER_TOKEN"], cfg.UpdaterPort, envMap["AEGIS_PEER_UPDATER_URLS"])
	}

	deployArgs := []string{"stack", "deploy"}
	if strings.TrimSpace(envMap["AEGIS_INFRA_REGISTRY"]) == "" {
		deployArgs = append(deployArgs, "--resolve-image", "never")
	}
	deployArgs = append(deployArgs, "-c", filepath.Join(swarmDir, "stack.infra.yml"))

	if len(cfg.Infra.Placement) > 0 {
		overrideYAML, err := RenderInfraOverrideYAML(cfg.Infra.Placement)
		if err != nil {
			return err
		}
		if overrideYAML != "" {
			overridePath := filepath.Join(swarmDir, "stack.infra.override.yml")
			if err := os.WriteFile(overridePath, []byte(overrideYAML), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", overridePath, err)
			}
			deployArgs = append(deployArgs, "-c", overridePath)
		}
	}
	deployArgs = append(deployArgs, "aegis-infra")

	fmt.Fprintf(e.Out, "Deploying infrastructure stack 'aegis-infra'...\n")
	if _, err := e.Runner.Run(ctx, envList, "docker", deployArgs...); err != nil {
		return fmt.Errorf("deploy aegis-infra: %w", err)
	}

	// Wait for aegis-infra_postgres to converge before running DB migrations in upgrade.sh
	if !e.SkipSystemd {
		fmt.Fprintf(e.Out, "Waiting for infrastructure services (postgres) to become ready...\n")
		for i := 0; i < 45; i++ {
			out, _ := e.Runner.Run(ctx, nil, "docker", "service", "ls", "--filter", "name=aegis-infra_postgres", "--format", "{{.Replicas}}")
			if strings.TrimSpace(out) == "1/1" {
				time.Sleep(2 * time.Second)
				break
			}
			time.Sleep(2 * time.Second)
		}
	}

	if upgradeBundle == "" {
		var err error
		upgradeBundle, err = findUpgradeBundle(filepath.Join(cfg.InstallDir, "bundles"), cfg.Version)
		if err != nil {
			return err
		}
	}
	if upgradeBundle == "" {
		return fmt.Errorf("no application upgrade bundle found in %s/bundles", cfg.InstallDir)
	}

	upgradeScript := filepath.Join(cfg.InstallDir, "deploy", "scripts", "upgrade.sh")
	upgradeEnv := append(envList,
		"AEGIS_ENV_FILE="+filepath.Join(swarmDir, ".env"),
		"AEGIS_WEB_ROOT="+filepath.Join(cfg.InstallDir, "web"),
		"AEGIS_STATE_DIR="+filepath.Join(cfg.InstallDir, "state"),
	)
	fmt.Fprintf(e.Out, "Deploying application stack via %s...\n", upgradeScript)
	if _, err := e.Runner.Run(ctx, upgradeEnv, "bash", upgradeScript, upgradeBundle); err != nil {
		return fmt.Errorf("run upgrade.sh: %w", err)
	}
	return nil
}

// Join configures a worker node to trust the primary's internal registry:3,
// joins the Docker Swarm, and installs the peer aegis-updater daemon.
func (e *Engine) Join(ctx context.Context, opts JoinOptions) error {
	if strings.TrimSpace(opts.ManagerIP) == "" || strings.TrimSpace(opts.JoinToken) == "" {
		return fmt.Errorf("--manager-ip and --join-token are required")
	}
	if opts.RegistryPort <= 0 {
		opts.RegistryPort = 5000
	}
	if opts.UpdaterPort <= 0 {
		opts.UpdaterPort = 18090
	}
	if err := e.Preflight(ctx); err != nil {
		return err
	}

	regAddr := fmt.Sprintf("%s:%d", opts.ManagerIP, opts.RegistryPort)
	if err := e.configureInsecureRegistry(ctx, regAddr); err != nil {
		return err
	}

	if _, err := e.Runner.Run(ctx, nil, "docker", "swarm", "join", "--token", opts.JoinToken, opts.ManagerIP+":2377"); err != nil {
		return fmt.Errorf("docker swarm join: %w", err)
	}

	// Stage deploy/ config files (mediamtx.yml, nginx.conf, etc.) on worker so split-infra bind mounts work out of the box
	if opts.BundleDir != "" {
		bundleDeploy := filepath.Join(opts.BundleDir, "deploy")
		if info, err := os.Stat(bundleDeploy); err == nil && info.IsDir() {
			if err := copyDir(bundleDeploy, "/opt/aegis/deploy"); err != nil {
				return fmt.Errorf("stage deploy configs on worker: %w", err)
			}
		}
	}

	if opts.UpdaterToken != "" {
		if err := e.installUpdater(ctx, opts.BundleDir, "/opt/aegis", "", opts.UpdaterToken, opts.UpdaterPort, ""); err != nil {
			return err
		}
	}

	fmt.Fprintf(e.Out, "Worker node joined Swarm (%s) and peer aegis-updater is ready on :%d.\n", opts.ManagerIP, opts.UpdaterPort)
	return nil
}

// AgentInstall installs a compute node (aegis-agent + aegis-runtime + aegis-updater) offline.
func (e *Engine) AgentInstall(ctx context.Context, opts AgentInstallOptions) error {
	if strings.TrimSpace(opts.PlatformIP) == "" || strings.TrimSpace(opts.AgentToken) == "" {
		return fmt.Errorf("--platform-ip and --agent-token are required")
	}
	if strings.TrimSpace(opts.InstallDir) == "" {
		opts.InstallDir = "/opt/aegis/agent"
	}
	if strings.TrimSpace(opts.Variant) == "" {
		opts.Variant = "cpu"
	}
	if strings.TrimSpace(opts.NodeID) == "" {
		h, _ := os.Hostname()
		if h == "" {
			h = "compute-01"
		}
		opts.NodeID = h
	}
	if opts.UpdaterPort <= 0 {
		opts.UpdaterPort = 18090
	}
	if err := e.Preflight(ctx); err != nil {
		return err
	}

	if err := os.MkdirAll(opts.InstallDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", opts.InstallDir, err)
	}
	if err := os.MkdirAll("/opt/aegis/agent-upgrades", 0o1777); err != nil {
		return fmt.Errorf("create agent-upgrades dir: %w", err)
	}

	agentTar := filepath.Join(opts.BundleDir, "agent-images.tar.gz")
	if _, err := os.Stat(agentTar); err == nil {
		fmt.Fprintf(e.Out, "Loading compute-node images from %s...\n", agentTar)
		if _, err := e.Runner.Run(ctx, nil, "docker", "load", "-i", agentTar); err != nil {
			return fmt.Errorf("docker load agent images: %w", err)
		}
	}

	srcCompose := filepath.Join(opts.BundleDir, "deploy", "agent", "docker-compose.yml")
	if _, err := os.Stat(srcCompose); err == nil {
		if err := copyFile(srcCompose, filepath.Join(opts.InstallDir, "docker-compose.yml"), 0o644); err != nil {
			return fmt.Errorf("copy docker-compose.yml: %w", err)
		}
	}

	agentYAML := fmt.Sprintf(`node_id: %s
ingest_addr: %s:9090
agent_token: %s
runtime_addr: 127.0.0.1:50051
heartbeat_interval_seconds: 10
sqlite_path: /var/lib/aegis-agent/buffer.db
`, opts.NodeID, opts.PlatformIP, opts.AgentToken)
	if err := os.WriteFile(filepath.Join(opts.InstallDir, "agent.yaml"), []byte(agentYAML), 0o600); err != nil {
		return fmt.Errorf("write agent.yaml: %w", err)
	}

	if _, err := e.Runner.Run(ctx, nil, "docker", "compose", "-f", filepath.Join(opts.InstallDir, "docker-compose.yml"), "up", "-d"); err != nil {
		return fmt.Errorf("docker compose up: %w", err)
	}

	fmt.Fprintf(e.Out, "Compute node %q started and connected to platform %s:9090.\n", opts.NodeID, opts.PlatformIP)
	return nil
}

func (e *Engine) configureInsecureRegistry(ctx context.Context, regAddr string) error {
	var existing []byte
	if raw, err := os.ReadFile(e.DaemonJSONPath); err == nil {
		existing = raw
	}
	merged, err := MergeInsecureRegistry(existing, regAddr)
	if err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(existing), bytes.TrimSpace(merged)) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(e.DaemonJSONPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(e.DaemonJSONPath, merged, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", e.DaemonJSONPath, err)
	}
	if !e.SkipSystemd {
		if _, err := e.Runner.Run(ctx, nil, "systemctl", "restart", "docker"); err != nil {
			return fmt.Errorf("restart docker after daemon.json update: %w", err)
		}
		time.Sleep(3 * time.Second)
	}
	return nil
}

func (e *Engine) bootstrapRegistryAndPushInfra(ctx context.Context, regAddr string, regPort int) error {
	// Ensure aegis-app_registry service is running on manager node
	if _, err := e.Runner.Run(ctx, nil, "docker", "service", "inspect", "aegis-app_registry"); err != nil {
		_, err = e.Runner.Run(ctx, nil, "docker", "service", "create",
			"--name", "aegis-app_registry",
			"--constraint", "node.role==manager",
			"--publish", fmt.Sprintf("published=%d,target=5000", regPort),
			"--mount", "type=volume,source=aegis_registry_data,target=/var/lib/registry",
			"registry:3",
		)
		if err != nil {
			return fmt.Errorf("start internal registry:3 service: %w", err)
		}
	}

	if !e.SkipSystemd {
		client := &http.Client{Timeout: 2 * time.Second}
		url := fmt.Sprintf("http://127.0.0.1:%d/v2/", regPort)
		ready := false
		for i := 0; i < 30; i++ {
			resp, err := client.Get(url)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
					break
				}
			}
			time.Sleep(1 * time.Second)
		}
		if !ready {
			return fmt.Errorf("internal registry:3 at %s did not become ready within 30s", url)
		}
	}

	for _, img := range InfraImages {
		if img == "registry:3" {
			continue
		}
		dst := regAddr + "/" + img
		if _, err := e.Runner.Run(ctx, nil, "docker", "tag", img, dst); err != nil {
			return fmt.Errorf("docker tag %s -> %s: %w", img, dst, err)
		}
		if _, err := e.Runner.Run(ctx, nil, "docker", "push", dst); err != nil {
			return fmt.Errorf("docker push %s: %w", dst, err)
		}
	}
	return nil
}

func (e *Engine) installUpdater(ctx context.Context, bundleDir, installDir, envFile, token string, port int, peerURLs string) error {
	if bundleDir != "" {
		srcBin := filepath.Join(bundleDir, "bin", "aegis-updater")
		if _, err := os.Stat(srcBin); err == nil {
			if err := copyFile(srcBin, e.UpdaterBinDst, 0o755); err != nil {
				return fmt.Errorf("install aegis-updater binary: %w", err)
			}
		}
	}

	var unit strings.Builder
	unit.WriteString("[Unit]\n")
	unit.WriteString("Description=AegisVision Host Zero-Downtime Updater & Metrics Daemon\n")
	unit.WriteString("After=network-online.target docker.service\n")
	unit.WriteString("Wants=network-online.target\n\n")
	unit.WriteString("[Service]\n")
	unit.WriteString("Type=simple\n")
	fmt.Fprintf(&unit, "ExecStart=%s\n", e.UpdaterBinDst)
	fmt.Fprintf(&unit, "Environment=AEGIS_UPDATER_ADDR=0.0.0.0:%d\n", port)
	fmt.Fprintf(&unit, "Environment=AEGIS_UPDATER_TOKEN=%s\n", token)
	if envFile != "" {
		fmt.Fprintf(&unit, "Environment=AEGIS_BUNDLES_DIR=%s/bundles\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_STATE_DIR=%s/state\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_WEB_ROOT=%s/web\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_UPGRADE_SCRIPT=%s/deploy/scripts/upgrade.sh\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_AGENT_UPGRADES_DIR=%s/agent-upgrades\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_AGENT_UPGRADE_SCRIPT=%s/deploy/scripts/upgrade-agent.sh\n", installDir)
		fmt.Fprintf(&unit, "Environment=AEGIS_ENV_FILE=%s\n", envFile)
	}
	if strings.TrimSpace(peerURLs) != "" {
		fmt.Fprintf(&unit, "Environment=AEGIS_PEER_UPDATER_URLS=%s\n", strings.TrimSpace(peerURLs))
	}
	unit.WriteString("Restart=always\nRestartSec=3\n\n[Install]\nWantedBy=multi-user.target\n")

	if err := os.MkdirAll(filepath.Dir(e.UpdaterUnitPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(e.UpdaterUnitPath, []byte(unit.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", e.UpdaterUnitPath, err)
	}

	if !e.SkipSystemd {
		_, _ = e.Runner.Run(ctx, nil, "systemctl", "daemon-reload")
		_, _ = e.Runner.Run(ctx, nil, "systemctl", "enable", "aegis-updater")
		if _, err := e.Runner.Run(ctx, nil, "systemctl", "restart", "aegis-updater"); err != nil {
			return fmt.Errorf("restart aegis-updater: %w", err)
		}
	}
	return nil
}

func findUpgradeBundle(dir, preferredVersion string) (string, error) {
	if preferredVersion != "" {
		exact := filepath.Join(dir, fmt.Sprintf("aegisvision-%s-upgrade.tar.gz", preferredVersion))
		if _, err := os.Stat(exact); err == nil {
			return exact, nil
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	var latest string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasPrefix(ent.Name(), "aegisvision-") && strings.HasSuffix(ent.Name(), "-upgrade.tar.gz") {
			latest = filepath.Join(dir, ent.Name())
		}
	}
	return latest, nil
}

func mapToEnvSlice(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}
