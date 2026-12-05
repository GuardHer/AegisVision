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
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "[错误] %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`aegisctl - AegisVision 离线安装与集群运维命令行工具

用法:
  aegisctl <命令> [选项] [参数]

安装与集群生命周期管理:
  init            首次安装平台（支持单机模式 single 或高可用主节点 ha-primary）
  deploy          按 cluster.yaml 应用基座分机编排并部署业务栈
  join            将新平台服务器加入已有 Swarm 高可用集群并安装对等 updater
  join-token      重新打印可直接复制的高可用工作节点加入命令与算力节点安装命令
  agent-install   算力节点（CPU / GPU）离线首次安装
  upgrade         基于离线升级包执行平台零中断滚动升级
  rollback        将平台服务与前端回滚至上一版本
  uninstall       卸载 AegisVision 集群服务与宿主机 aegis-updater

日常运维与故障排查:
  status          查看 Swarm 节点、服务副本及宿主机 updater 状态
  doctor          执行集群健康体检与配置自检（输出 [OK]/[WARN]/[FAIL]）
  logs            按服务简称查看或实时跟踪日志（api、ingest、mediamtx、updater 等）
  restart         对指定服务（或宿主机 updater）执行零中断滚动重启
  scale           弹性扩缩容无状态 Go 服务（如 api=3 ingest=3）并自动持久化至 .env
  backup          在线导出压缩的 PostgreSQL 备份（默认保存至 /opt/aegis/backups/）
  restore         从 .sql.gz 备份文件恢复 PostgreSQL 数据库
  diag            一键收集脱敏的离线故障诊断包（.tar.gz），用于问题排查

通用命令:
  help [命令]     查看指定子命令的详细参数与使用示例
  version         查看 aegisctl 版本与构建信息

运行 'aegisctl help <命令>' 查看具体参数说明与示例。
`)
}

var subcommandHelp = map[string]string{
	"init": `aegisctl init - 首次安装 AegisVision 平台（单机模式或高可用主节点）

用法:
  aegisctl init [选项]

选项:
  --mode single|ha-primary   部署模式（默认: single）
  --config PATH              声明式集群配置文件 cluster.yaml 路径
  --advertise-ip IP          本机局域网 IP 地址（用于 WebRTC 与 Swarm 通信）
  --http-port PORT           Nginx HTTP 监听端口（默认: 8088）
  --registry-port PORT       高可用模式下内置镜像仓库 registry:3 端口（默认: 5000）
  --install-dir DIR          平台安装根目录（默认: /opt/aegis）
  --bundle-dir DIR           安装包解压目录（默认自动探测）
  --defer-stacks             仅初始化 Swarm 与 registry:3，等待工作节点加入后再执行 deploy
  --non-interactive          关闭交互式提示（适合自动化脚本）

示例:
  sudo aegisctl init --mode single --advertise-ip 192.168.0.114 --non-interactive
  sudo aegisctl init --mode ha-primary --advertise-ip 192.168.0.114 --defer-stacks --non-interactive
`,
	"deploy": `aegisctl deploy - 应用 cluster.yaml（含基座分机调度约束）并部署平台服务栈

用法:
  aegisctl deploy [--config /opt/aegis/deploy/cluster.yaml] [--upgrade-bundle 路径]

选项:
  --config PATH              cluster.yaml 配置文件路径（默认: /opt/aegis/deploy/cluster.yaml）
  --upgrade-bundle PATH      可选，手动指定离线业务升级包路径

示例:
  sudo aegisctl deploy --config /opt/aegis/deploy/cluster.yaml
`,
	"join": `aegisctl join - 将新平台服务器作为工作节点加入已有 Swarm 高可用集群

用法:
  aegisctl join --manager-ip IP --join-token TOKEN --updater-token TOKEN [--registry-port 5000] [--updater-port 18090]

选项:
  --manager-ip IP            主节点（Swarm Manager）局域网 IP
  --join-token TOKEN         Swarm Worker 加入令牌（由主节点 init 或 join-token 输出）
  --updater-token TOKEN      集群共享的 AEGIS_UPDATER_TOKEN
  --registry-port PORT       主节点内置 registry:3 端口（默认: 5000）
  --updater-port PORT        本机对等 aegis-updater 监听端口（默认: 18090）
  --bundle-dir DIR           安装包解压目录（默认自动探测）

示例:
  sudo aegisctl join --manager-ip 192.168.0.114 --join-token SWMTKN-... --updater-token <TOKEN>
`,
	"join-token": `aegisctl join-token - 重新打印高可用工作节点加入命令与算力节点安装命令

用法:
  aegisctl join-token [--env /opt/aegis/deploy/swarm/.env]

选项:
  --env PATH                 指定 .env 配置文件路径（默认自动查找）
`,
	"agent-install": `aegisctl agent-install - 算力节点离线首次安装（CPU / GPU）

用法:
  aegisctl agent-install --platform-ip IP --agent-token TOKEN [--node-id ID] [--variant cpu|gpu] [--install-dir /opt/aegis/agent]

选项:
  --platform-ip IP           平台服务器 IP 或 VIP 地址
  --agent-token TOKEN        平台共享的 AEGIS_AGENT_TOKEN
  --node-id ID               算力节点唯一标识（默认使用主机名）
  --variant cpu|gpu          推理运行时版本（默认: cpu）
  --install-dir DIR          算力节点安装目录（默认: /opt/aegis/agent）
  --bundle-dir DIR           算力节点安装包解压目录（默认自动探测）

示例:
  sudo aegisctl agent-install --platform-ip 192.168.0.114 --agent-token <TOKEN> --node-id gpu-node-01 --variant gpu
`,
	"status": `aegisctl status - 查看 Swarm 节点、服务副本状态及宿主机 updater 状态

用法:
  aegisctl status
`,
	"doctor": `aegisctl doctor - 执行集群健康体检与配置自检

用法:
  aegisctl doctor [--env /opt/aegis/deploy/swarm/.env]

选项:
  --env PATH                 指定 .env 配置文件路径（默认自动查找）

检查项:
  Docker Engine、Swarm 节点在线状态、服务副本收敛、daemon.json 私有仓库配置、
  宿主机 aegis-updater、API /healthz、内置 registry:3 /v2/ 以及对等节点 updater 连通性。
`,
	"logs": `aegisctl logs - 使用服务简称查看或实时跟踪日志

用法:
  aegisctl logs <服务名> [--tail 100] [-f]

选项:
  --tail N                   显示末尾日志行数（默认: 100）
  -f                         实时跟踪日志输出

支持的服务简称:
  api, scheduler, ingest, ws, dispatcher, registry, postgres (pg),
  redis, rabbitmq (mq), minio, mediamtx, nginx, updater

示例:
  aegisctl logs api --tail 200
  aegisctl logs mediamtx -f
  aegisctl logs updater --tail 50
`,
	"restart": `aegisctl restart - 对指定服务执行零中断滚动重启

用法:
  aegisctl restart <服务名>

示例:
  sudo aegisctl restart api
  sudo aegisctl restart mediamtx
  sudo aegisctl restart updater
`,
	"scale": `aegisctl scale - 横向扩缩容无状态 Go 服务并自动持久化至 .env

用法:
  aegisctl scale [--env PATH] <服务名>=<副本数> [<服务名>=<副本数> ...]

选项:
  --env PATH                 指定 .env 配置文件路径（默认自动查找）

支持扩缩容的服务:
  api, scheduler, ingest, ws, dispatcher（副本数范围: 1~20）

示例:
  sudo aegisctl scale api=3 ingest=3 ws=3
`,
	"backup": `aegisctl backup - 在线创建压缩的 PostgreSQL 数据库备份（.sql.gz）

用法:
  aegisctl backup [--env PATH] [--out /opt/aegis/backups/custom.sql.gz]

选项:
  --env PATH                 指定 .env 配置文件路径（默认自动查找）
  --out PATH                 自定义输出 .sql.gz 备份路径（默认保存至 /opt/aegis/backups/）
`,
	"restore": `aegisctl restore - 从 .sql.gz 备份文件恢复 PostgreSQL 数据库

用法:
  aegisctl restore [--yes] [--env PATH] <备份文件.sql.gz>

选项:
  --yes                      跳过确认提示直接恢复
  --env PATH                 指定 .env 配置文件路径（默认自动查找）
`,
	"diag": `aegisctl diag - 一键收集脱敏的离线故障诊断包（.tar.gz）

用法:
  aegisctl diag [--out aegisvision-diag.tar.gz] [--tail 300] [--env PATH]

选项:
  --out PATH                 输出诊断包路径（默认: ./aegisvision-diag-YYYYMMDD-HHMMSS.tar.gz）
  --tail N                   每个服务采集的末尾日志行数（默认: 300）
  --env PATH                 指定 .env 配置文件路径（默认自动查找）

说明:
  .env 中所有 PASSWORD / SECRET / TOKEN 敏感字段会自动脱敏为 ***REDACTED***。
`,
	"upgrade": `aegisctl upgrade - 使用离线升级包执行平台零中断滚动升级

用法:
  sudo aegisctl upgrade <aegisvision-X.Y.Z-upgrade.tar.gz>
`,
	"rollback": `aegisctl rollback - 将平台服务与前端回滚至上一版本

用法:
  sudo aegisctl rollback
`,
	"uninstall": `aegisctl uninstall - 卸载 AegisVision 服务栈与宿主机 aegis-updater

用法:
  sudo aegisctl uninstall [--yes] [--purge-data]

选项:
  --yes                      跳过确认提示直接卸载
  --purge-data               同时删除持久化 Docker 数据卷（高危，数据不可恢复）
`,
}

func printSubcommandHelp(cmd string) {
	if txt, ok := subcommandHelp[cmd]; ok {
		fmt.Print(txt)
		return
	}
	fmt.Fprintf(os.Stderr, "未找到命令 %q 的帮助信息。\n\n", cmd)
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
