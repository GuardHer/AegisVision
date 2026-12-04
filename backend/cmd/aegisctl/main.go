package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aegisvision/backend/internal/installer"
	"aegisvision/backend/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "-version", "--version", "version":
		fmt.Println(version.Current("aegisctl").String())
		return
	case "-h", "--help", "help":
		printUsage()
		return
	}

	ctx := context.Background()
	runner := &installer.ExecRunner{StreamOut: os.Stdout}
	eng := installer.NewEngine(runner, os.Stdout)

	var err error
	switch os.Args[1] {
	case "init":
		err = runInit(ctx, eng, os.Args[2:])
	case "deploy":
		err = runDeploy(ctx, eng, os.Args[2:])
	case "join":
		err = runJoin(ctx, eng, os.Args[2:])
	case "agent-install":
		err = runAgentInstall(ctx, eng, os.Args[2:])
	case "status":
		err = runStatus(ctx, runner)
	case "upgrade":
		err = runUpgrade(ctx, runner, os.Args[2:])
	case "rollback":
		err = runRollback(ctx, runner, os.Args[2:])
	case "uninstall":
		err = runUninstall(ctx, runner, os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "[ERROR] %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`aegisctl - AegisVision Offline Installer & Cluster Operations CLI

Usage:
  aegisctl init          [--mode single|ha-primary] [--config cluster.yaml] [--advertise-ip IP] [--http-port 8088] [--defer-stacks] [--non-interactive] [--bundle-dir DIR]
  aegisctl deploy        [--config /opt/aegis/deploy/cluster.yaml] [--upgrade-bundle PATH]
  aegisctl join          --manager-ip IP --join-token TOKEN --updater-token TOKEN [--registry-port 5000] [--bundle-dir DIR]
  aegisctl agent-install --platform-ip IP --agent-token TOKEN [--node-id ID] [--variant cpu|gpu] [--bundle-dir DIR]
  aegisctl status
  aegisctl upgrade       <aegisvision-X.Y.Z-upgrade.tar.gz>
  aegisctl rollback
  aegisctl uninstall     [--yes] [--purge-data]
  aegisctl -version
`)
}

func defaultBundleDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	dir := filepath.Dir(exe)
	if filepath.Base(dir) == "bin" {
		return filepath.Dir(dir)
	}
	return "."
}

func runInit(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	mode := fs.String("mode", "", "Deployment mode: single | ha-primary")
	cfgPath := fs.String("config", "", "Path to declarative cluster.yaml")
	advertiseIP := fs.String("advertise-ip", "", "Host LAN IP address")
	httpPort := fs.Int("http-port", 0, "Nginx HTTP port (default 8088)")
	registryPort := fs.Int("registry-port", 0, "Internal registry:3 port in HA mode (default 5000)")
	installDir := fs.String("install-dir", "/opt/aegis", "Target installation root")
	bundleDir := fs.String("bundle-dir", defaultBundleDir(), "Extracted installer directory")
	deferStacks := fs.Bool("defer-stacks", false, "Bootstrap Swarm & registry:3 only, defer stack deploy until workers join")
	nonInteractive := fs.Bool("non-interactive", false, "Skip interactive prompts")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var cfg installer.ClusterConfig
	if *cfgPath != "" {
		loaded, err := installer.LoadClusterConfig(*cfgPath)
		if err != nil {
			return err
		}
		cfg = loaded
	} else {
		cfg.Version = version.Version
	}

	if *mode != "" {
		cfg.Mode = *mode
	}
	if *advertiseIP != "" {
		cfg.AdvertiseIP = *advertiseIP
	}
	if *httpPort > 0 {
		cfg.HTTPPort = *httpPort
	}
	if *registryPort > 0 {
		cfg.RegistryPort = *registryPort
	}
	if *installDir != "" {
		cfg.InstallDir = *installDir
	}

	if !*nonInteractive && *cfgPath == "" {
		reader := bufio.NewReader(os.Stdin)
		if cfg.Mode == "" {
			cfg.Mode = prompt(reader, "Deployment mode [single / ha-primary]", installer.ModeSingle)
		}
		if cfg.AdvertiseIP == "" {
			cfg.AdvertiseIP = prompt(reader, "Server LAN IP address (for WebRTC & Swarm)", "127.0.0.1")
		}
	}
	cfg.ApplyDefaults()

	return eng.Init(ctx, installer.InitOptions{
		Config:      cfg,
		BundleDir:   *bundleDir,
		DeferStacks: *deferStacks,
	})
}

func runDeploy(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ExitOnError)
	cfgPath := fs.String("config", "/opt/aegis/deploy/cluster.yaml", "Path to cluster.yaml")
	upgradeBundle := fs.String("upgrade-bundle", "", "Optional path to upgrade bundle")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := installer.LoadClusterConfig(*cfgPath)
	if err != nil {
		return err
	}
	envPath := filepath.Join(cfg.InstallDir, "deploy", "swarm", ".env")
	var existing map[string]string
	if raw, err := os.ReadFile(envPath); err == nil {
		existing = installer.ParseEnvFile(string(raw))
	}
	envMap, err := installer.GenerateEnv(cfg, existing)
	if err != nil {
		return err
	}
	if err := os.WriteFile(envPath, []byte(installer.RenderEnvFile(envMap)), 0o600); err != nil {
		return err
	}
	return eng.DeployStacks(ctx, cfg, envMap, *upgradeBundle)
}

func runJoin(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("join", flag.ExitOnError)
	managerIP := fs.String("manager-ip", "", "Primary Swarm Manager IP")
	joinToken := fs.String("join-token", "", "Swarm worker join token")
	updaterToken := fs.String("updater-token", "", "Shared AEGIS_UPDATER_TOKEN")
	registryPort := fs.Int("registry-port", 5000, "Internal registry:3 port on manager")
	updaterPort := fs.Int("updater-port", 18090, "Local peer aegis-updater listen port")
	bundleDir := fs.String("bundle-dir", defaultBundleDir(), "Extracted installer directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return eng.Join(ctx, installer.JoinOptions{
		ManagerIP:    *managerIP,
		JoinToken:    *joinToken,
		UpdaterToken: *updaterToken,
		RegistryPort: *registryPort,
		UpdaterPort:  *updaterPort,
		BundleDir:    *bundleDir,
	})
}

func runAgentInstall(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("agent-install", flag.ExitOnError)
	platformIP := fs.String("platform-ip", "", "Platform server IP or VIP")
	agentToken := fs.String("agent-token", "", "Shared AEGIS_AGENT_TOKEN")
	nodeID := fs.String("node-id", "", "Unique compute node ID (defaults to hostname)")
	variant := fs.String("variant", "cpu", "Runtime variant: cpu | gpu")
	installDir := fs.String("install-dir", "/opt/aegis/agent", "Target compute-node directory")
	bundleDir := fs.String("bundle-dir", defaultBundleDir(), "Extracted agent bundle directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return eng.AgentInstall(ctx, installer.AgentInstallOptions{
		PlatformIP: *platformIP,
		AgentToken: *agentToken,
		NodeID:     *nodeID,
		Variant:    *variant,
		InstallDir: *installDir,
		BundleDir:  *bundleDir,
	})
}

func runStatus(ctx context.Context, r *installer.ExecRunner) error {
	fmt.Println("=== Swarm Nodes ===")
	_, _ = r.Run(ctx, nil, "docker", "node", "ls")
	fmt.Println("\n=== Swarm Services ===")
	_, _ = r.Run(ctx, nil, "docker", "service", "ls")
	fmt.Println("\n=== Host Updater ===")
	_, _ = r.Run(ctx, nil, "systemctl", "is-active", "aegis-updater")
	return nil
}

func runUpgrade(ctx context.Context, r *installer.ExecRunner, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: aegisctl upgrade <aegisvision-X.Y.Z-upgrade.tar.gz>")
	}
	script := "/opt/aegis/deploy/scripts/upgrade.sh"
	if _, err := os.Stat(script); err != nil {
		script = "/opt/aegis/repo/deploy/scripts/upgrade.sh"
	}
	_, err := r.Run(ctx, []string{
		"AEGIS_ENV_FILE=" + resolveEnvFile(),
		"AEGIS_WEB_ROOT=/opt/aegis/web",
		"AEGIS_STATE_DIR=/opt/aegis/state",
	}, "bash", script, args[0])
	return err
}

func runRollback(ctx context.Context, r *installer.ExecRunner, _ []string) error {
	script := "/opt/aegis/deploy/scripts/upgrade.sh"
	if _, err := os.Stat(script); err != nil {
		script = "/opt/aegis/repo/deploy/scripts/upgrade.sh"
	}
	_, err := r.Run(ctx, []string{
		"AEGIS_ENV_FILE=" + resolveEnvFile(),
		"AEGIS_WEB_ROOT=/opt/aegis/web",
		"AEGIS_STATE_DIR=/opt/aegis/state",
	}, "bash", script, "--rollback")
	return err
}

func runUninstall(ctx context.Context, r *installer.ExecRunner, args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	yes := fs.Bool("yes", false, "Confirm uninstallation without prompt")
	purgeData := fs.Bool("purge-data", false, "Also remove persistent Docker data volumes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*yes {
		reader := bufio.NewReader(os.Stdin)
		ans := prompt(reader, "Remove AegisVision Swarm stacks and aegis-updater? [y/N]", "N")
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			fmt.Println("Aborted.")
			return nil
		}
	}
	_, _ = r.Run(ctx, nil, "docker", "stack", "rm", "aegis-app")
	_, _ = r.Run(ctx, nil, "docker", "stack", "rm", "aegis-infra")
	_, _ = r.Run(ctx, nil, "systemctl", "disable", "--now", "aegis-updater")
	if *purgeData {
		for _, v := range []string{"aegis_postgres_data", "aegis_redis_data", "aegis_rabbitmq_data", "aegis_minio_data", "aegis_mediamtx_recordings", "aegis_registry_data"} {
			_, _ = r.Run(ctx, nil, "docker", "volume", "rm", "-f", v)
		}
	}
	fmt.Println("AegisVision stacks and aegis-updater removed.")
	return nil
}

func resolveEnvFile() string {
	if p := os.Getenv("AEGIS_ENV_FILE"); p != "" {
		return p
	}
	if _, err := os.Stat("/opt/aegis/deploy/swarm/.env"); err == nil {
		return "/opt/aegis/deploy/swarm/.env"
	}
	return "/opt/aegis/repo/deploy/swarm/.env"
}

func prompt(reader *bufio.Reader, label, def string) string {
	fmt.Printf("%s [%s]: ", label, def)
	line, _ := reader.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		return def
	}
	return line
}
