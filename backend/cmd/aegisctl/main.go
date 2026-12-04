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
		if len(os.Args) >= 3 {
			printSubcommandHelp(os.Args[2])
		} else {
			printUsage()
		}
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
	case "join-token":
		err = runJoinToken(ctx, eng, os.Args[2:])
	case "agent-install":
		err = runAgentInstall(ctx, eng, os.Args[2:])
	case "status":
		err = runStatus(ctx, runner)
	case "doctor":
		err = runDoctor(ctx, eng, os.Args[2:])
	case "logs":
		err = runLogs(ctx, eng, os.Args[2:])
	case "restart":
		err = runRestart(ctx, eng, os.Args[2:])
	case "scale":
		err = runScale(ctx, eng, os.Args[2:])
	case "backup":
		err = runBackup(ctx, eng, os.Args[2:])
	case "restore":
		err = runRestore(ctx, eng, os.Args[2:])
	case "diag":
		err = runDiag(ctx, eng, os.Args[2:])
	case "upgrade":
		err = runUpgrade(ctx, runner, os.Args[2:])
	case "rollback":
		err = runRollback(ctx, runner, os.Args[2:])
	case "uninstall":
		err = runUninstall(ctx, runner, os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %s\n\n", os.Args[1])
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
  aegisctl <command> [flags] [args]

Installation & Cluster Lifecycle:
  init            First-time platform installation (single-node or HA primary)
  deploy          Apply cluster.yaml (split-infra placement) and deploy stacks
  join            Join a new platform server as a Swarm HA worker + peer updater
  join-token      Re-print ready-to-copy HA worker join & compute-node install commands
  agent-install   First-time offline installation on a compute node (CPU / GPU)
  upgrade         Zero-downtime platform upgrade from an offline upgrade bundle
  rollback        Roll back platform services & frontend to the previous version
  uninstall       Remove AegisVision stacks and host aegis-updater

Day-2 Operations & Troubleshooting:
  status          Show Swarm nodes, service replicas, and host updater status
  doctor          Run full preflight / cluster health diagnostics ([OK]/[WARN]/[FAIL])
  logs            View or follow logs for any service alias (api, ingest, mediamtx, updater...)
  restart         Zero-downtime rolling restart of a service (or systemd updater)
  scale           Scale stateless Go services (e.g. api=3 ingest=3) and persist to .env
  backup          Create a compressed PostgreSQL backup in /opt/aegis/backups/
  restore         Restore PostgreSQL from a .sql.gz backup file
  diag            Collect a redacted offline diagnostic .tar.gz bundle for support

General:
  help [command]  Show detailed help and examples for a specific command
  version         Show aegisctl version and build metadata

Run 'aegisctl help <command>' for detailed flags and examples.
`)
}

var subcommandHelp = map[string]string{
	"init": `aegisctl init - First-time platform installation (single-node or HA primary)

Usage:
  aegisctl init [flags]

Flags:
  --mode single|ha-primary   Deployment mode (default: single)
  --config PATH              Declarative cluster.yaml path
  --advertise-ip IP          Host LAN IP address (for WebRTC & Swarm)
  --http-port PORT           Nginx HTTP listen port (default: 8088)
  --registry-port PORT       Internal registry:3 port in HA mode (default: 5000)
  --install-dir DIR          Installation root (default: /opt/aegis)
  --bundle-dir DIR           Extracted installer directory (auto-detected)
  --defer-stacks             Bootstrap Swarm & registry:3 only, wait for workers before deploy
  --non-interactive          Disable interactive prompts

Examples:
  sudo aegisctl init --mode single --advertise-ip 192.168.0.114 --non-interactive
  sudo aegisctl init --mode ha-primary --advertise-ip 192.168.0.114 --defer-stacks --non-interactive
`,
	"deploy": `aegisctl deploy - Apply cluster.yaml (including split-infra placement) and deploy stacks

Usage:
  aegisctl deploy [--config /opt/aegis/deploy/cluster.yaml] [--upgrade-bundle PATH]

Example:
  sudo aegisctl deploy --config /opt/aegis/deploy/cluster.yaml
`,
	"join": `aegisctl join - Join a platform server to an existing Swarm HA cluster

Usage:
  aegisctl join --manager-ip IP --join-token TOKEN --updater-token TOKEN [--registry-port 5000] [--updater-port 18090]

Example:
  sudo aegisctl join --manager-ip 192.168.0.114 --join-token SWMTKN-... --updater-token <TOKEN>
`,
	"join-token": `aegisctl join-token - Print ready-to-copy HA worker join & compute-node install commands

Usage:
  aegisctl join-token [--env /opt/aegis/deploy/swarm/.env]
`,
	"agent-install": `aegisctl agent-install - First-time offline installation on a compute node

Usage:
  aegisctl agent-install --platform-ip IP --agent-token TOKEN [--node-id ID] [--variant cpu|gpu] [--install-dir /opt/aegis/agent]

Example:
  sudo aegisctl agent-install --platform-ip 192.168.0.114 --agent-token <TOKEN> --node-id gpu-node-01 --variant gpu
`,
	"status": `aegisctl status - Show Swarm nodes, service replicas, and host updater status

Usage:
  aegisctl status
`,
	"doctor": `aegisctl doctor - Run cluster health & configuration diagnostics

Usage:
  aegisctl doctor [--env /opt/aegis/deploy/swarm/.env]

Checks:
  Docker Engine, Swarm nodes, service convergence, daemon.json, aegis-updater,
  API /healthz, internal registry:3 /v2/, and peer_updaters reachability.
`,
	"logs": `aegisctl logs - View or follow service logs using short aliases

Usage:
  aegisctl logs <service> [--tail 100] [-f]

Aliases:
  api, scheduler, ingest, ws, dispatcher, registry, postgres (pg),
  redis, rabbitmq (mq), minio, mediamtx, nginx, updater

Examples:
  aegisctl logs api --tail 200
  aegisctl logs mediamtx -f
  aegisctl logs updater --tail 50
`,
	"restart": `aegisctl restart - Zero-downtime rolling restart of a service

Usage:
  aegisctl restart <service>

Examples:
  sudo aegisctl restart api
  sudo aegisctl restart mediamtx
  sudo aegisctl restart updater
`,
	"scale": `aegisctl scale - Horizontally scale stateless Go services and persist to .env

Usage:
  aegisctl scale [--env PATH] <service>=<replicas> [<service>=<replicas> ...]

Scalable services: api, scheduler, ingest, ws, dispatcher (1..20 replicas)

Example:
  sudo aegisctl scale api=3 ingest=3 ws=3
`,
	"backup": `aegisctl backup - Create a compressed PostgreSQL backup (.sql.gz)

Usage:
  aegisctl backup [--env PATH] [--out /opt/aegis/backups/custom.sql.gz]
`,
	"restore": `aegisctl restore - Restore PostgreSQL from a .sql.gz backup file

Usage:
  aegisctl restore [--yes] [--env PATH] <backup.sql.gz>
`,
	"diag": `aegisctl diag - Collect a redacted offline diagnostic tarball for troubleshooting

Usage:
  aegisctl diag [--out aegisvision-diag.tar.gz] [--tail 300] [--env PATH]

Note: All PASSWORD/SECRET/TOKEN values in .env are automatically masked as ***REDACTED***.
`,
	"upgrade": `aegisctl upgrade - Zero-downtime platform upgrade from an offline upgrade bundle

Usage:
  sudo aegisctl upgrade <aegisvision-X.Y.Z-upgrade.tar.gz>
`,
	"rollback": `aegisctl rollback - Roll back platform services & frontend to previous version

Usage:
  sudo aegisctl rollback
`,
	"uninstall": `aegisctl uninstall - Remove AegisVision stacks and host aegis-updater

Usage:
  sudo aegisctl uninstall [--yes] [--purge-data]
`,
}

func printSubcommandHelp(cmd string) {
	if txt, ok := subcommandHelp[cmd]; ok {
		fmt.Print(txt)
		return
	}
	fmt.Fprintf(os.Stderr, "No help topic for %q.\n\n", cmd)
	printUsage()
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
	fs.Usage = func() { printSubcommandHelp("init") }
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
	fs.Usage = func() { printSubcommandHelp("deploy") }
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
	fs.Usage = func() { printSubcommandHelp("join") }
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

func runJoinToken(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("join-token", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("join-token") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return eng.PrintJoinTokens(ctx, *envFile)
}

func runAgentInstall(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("agent-install", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("agent-install") }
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

func runDoctor(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("doctor") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Suppress raw docker info stdout spam during doctor; only print structured [OK]/[WARN]/[FAIL] lines
	quietEng := installer.NewEngine(&installer.ExecRunner{}, os.Stdout)
	quietEng.DaemonJSONPath = eng.DaemonJSONPath
	report := quietEng.Doctor(ctx, *envFile)
	if report.HasFailures() {
		return fmt.Errorf("doctor detected one or more FAIL checks")
	}
	return nil
}

func runLogs(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("logs") }
	tail := fs.Int("tail", 100, "Number of lines to show from the end")
	follow := fs.Bool("f", false, "Follow log output")
	// Allow service name before flags (e.g. `aegisctl logs api --tail 50`)
	var svc string
	var flagArgs []string
	for _, a := range args {
		if svc == "" && !strings.HasPrefix(a, "-") {
			svc = a
			continue
		}
		flagArgs = append(flagArgs, a)
	}
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if svc == "" && fs.NArg() > 0 {
		svc = fs.Arg(0)
	}
	if svc == "" {
		printSubcommandHelp("logs")
		return fmt.Errorf("service name is required")
	}
	return eng.ServiceLogs(ctx, svc, *tail, *follow)
}

func runRestart(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("restart", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("restart") }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		printSubcommandHelp("restart")
		return fmt.Errorf("service name is required")
	}
	return eng.RestartService(ctx, fs.Arg(0))
}

func runScale(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("scale", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("scale") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		printSubcommandHelp("scale")
		return fmt.Errorf("at least one <service>=<replicas> spec is required")
	}
	return eng.Scale(ctx, *envFile, fs.Args())
}

func runBackup(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("backup") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	outFile := fs.String("out", "", "Optional output .sql.gz file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	quietEng := installer.NewEngine(&installer.ExecRunner{}, os.Stdout)
	_, err := quietEng.BackupPostgres(ctx, *envFile, *outFile)
	return err
}

func runRestore(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("restore") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	yes := fs.Bool("yes", false, "Confirm restore without interactive prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		printSubcommandHelp("restore")
		return fmt.Errorf("backup .sql.gz file path is required")
	}
	backupFile := fs.Arg(0)
	if !*yes {
		reader := bufio.NewReader(os.Stdin)
		ans := prompt(reader, fmt.Sprintf("Restore PostgreSQL from %s? This may overwrite existing data [y/N]", backupFile), "N")
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			fmt.Println("Aborted.")
			return nil
		}
	}
	return eng.RestorePostgres(ctx, *envFile, backupFile)
}

func runDiag(ctx context.Context, eng *installer.Engine, args []string) error {
	fs := flag.NewFlagSet("diag", flag.ExitOnError)
	fs.Usage = func() { printSubcommandHelp("diag") }
	envFile := fs.String("env", resolveEnvFile(), "Path to .env file")
	outTar := fs.String("out", "", "Output .tar.gz path (default: ./aegisvision-diag-YYYYMMDD-HHMMSS.tar.gz)")
	tail := fs.Int("tail", 300, "Log lines per service")
	if err := fs.Parse(args); err != nil {
		return err
	}
	quietEng := installer.NewEngine(&installer.ExecRunner{}, os.Stdout)
	return quietEng.CollectDiag(ctx, *envFile, *outTar, *tail)
}

func runUpgrade(ctx context.Context, r *installer.ExecRunner, args []string) error {
	if len(args) < 1 || args[0] == "-h" || args[0] == "--help" {
		printSubcommandHelp("upgrade")
		if len(args) < 1 {
			return fmt.Errorf("upgrade bundle path is required")
		}
		return nil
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

func runRollback(ctx context.Context, r *installer.ExecRunner, args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		printSubcommandHelp("rollback")
		return nil
	}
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
	fs.Usage = func() { printSubcommandHelp("uninstall") }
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
