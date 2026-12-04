# AegisVision 离线首次安装包与 `aegisctl` 运维脚手架设计文档

- **日期**：2026-12-04
- **状态**：待确认
- **适用范围**：AegisVision 离线内网客户现场的**首次交付安装**（单机 / 多机 HA / 跨机拆分基座 / 算力节点）、日常轻量零中断升级与 Jenkins 标准化打包流水线。

---

## 1. 背景与痛点

当前 Jenkins 产出的 3 个离线归档包（`aegisvision-infra-offline.tar.gz`、`aegisvision-<ver>-upgrade.tar.gz`、`aegisvision-agent-<ver>-<cpu|gpu>.tar.gz`）仅包含 Docker 镜像与前端静态资源，**缺少**：
1. 运行编排与配置模板（`stack.infra.yml`、`stack.app.yml`、`stack.ha.yml`、`.env.example`、`nginx.conf`、`mediamtx.yml`、`keepalived` 模板、`agent/docker-compose.yml`）；
2. 预编译宿主机二进制（`aegis-updater`、`aegisctl`），导致目标机仍依赖源码仓库或 Go 环境；
3. 开箱即用的首次安装与多机基座拆分引导能力（环境预检、自动生成强随机密钥、Swarm 初始化、`registry:3` 镜像分发、跨机基座落点分配、从节点一键加入）。

## 2. 目标、非目标与约束

### 目标
1. **脱离源码仓库独立交付**：客户现场空白 Linux 服务器（已预装 Docker）拿到安装包即可通过 `./install.sh` 或 `aegisctl` 完成全部初始化，无需 `git clone`、无需 Go/Node/Python/`jq`。
2. **三类标准交付包收口**：
   - 平台首次完整安装包：`aegisvision-<VERSION>-platform-installer-linux-amd64.tar.gz`
   - 平台轻量增量升级包：`aegisvision-<VERSION>-upgrade.tar.gz`（完全兼容现有 Web UI 零中断升级）
   - 算力机一体包：`aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz`（**一包两用**：既可首次一键安装算力机，也可直接上传 Web UI 批量远程升级）
3. **支持多机 HA 与基座自由拆分**：同一份平台完整包同时服务于单机、HA 主节点、HA 从节点；通过 `registry:3` 分发基座与应用镜像，并支持通过 `cluster.yaml` 或交互向导将 PostgreSQL / Redis / RabbitMQ / MinIO / MediaMTX 自由分配到 VM1 / VM2 / VM3 等不同服务器。
4. **纯 Go 静态单文件脚手架 `aegisctl`**：与 `backend/` 统一构建（`CGO_ENABLED=0`），覆盖单元测试，保留薄壳 `install.sh` / `install-agent.sh` 入口。

### 非目标
- 不打包 Docker Engine 离线 RPM/DEB 安装包（前置假设：客户 Linux 主机已预装 Docker Engine 与 Docker Compose 插件）。
- 不引入 PostgreSQL 主从复制或 MinIO 自动备份恢复（保持既有范围决策）。
- 不改动现有后端业务服务架构及 6 个核心进程的包隔离红线。

### 全局约束
- 纯 Go（`CGO_ENABLED=0`），`backend/internal/installer` 与 `backend/cmd/aegisctl` 不直接 `import` 任何业务服务包（`api`/`scheduler`/`ingest`/`ws`/`notifier`/`evidence`/`agent`）。
- 全链路离线内网零公网依赖；所有脚本（`.sh`/`.yml`）强制 LF 换行并通过 `bash -n` 校验。
- 100% 向后兼容既有 `upgrade.sh`、`upgrade-agent.sh` 和 Web UI 在线升级接口。

---

## 3. 方案选型（Approaches）

| 方案 | 说明 | 权衡 | 结论 |
| :--- | :--- | :--- | :--- |
| **方案 A：三类标准化离线包 + 纯 Go 脚手架 `aegisctl` + 薄壳 `install.sh`** | 平台首次整包 / 轻量升级包 / 算力一体包分离；`aegisctl` 负责预检、交互/声明式 `cluster.yaml` 解析、密钥与 `.env` 生成、基座拆分覆盖文件生成、Swarm/Registry/Updater 编排；底层复用既有 `stack.*.yml` 与 `upgrade.sh` | 比纯 Bash 多约 600 行 Go 代码，但零目标机工具依赖、跨国产 OS 稳定、支持单元测试与清晰的中文错误提示 | **采用** |
| 方案 B：纯 Bash `install.sh` | 全部交互向导、YAML/JSON 生成与预检用 Bash 实现 | 跨发行版依赖 `jq`/`python3`/`sed` 脆弱，难以维护多机基座拆分与单元测试 | 放弃 |
| 方案 C：单一 `makeself` `.run` 巨包 | 将平台 + 算力机镜像合并为一个 800MB~4GB 自解压文件 | 无法复用日常升级，平台机与算力机解耦部署时传输大量冗余镜像 | 放弃 |

---

## 4. 交付包结构设计

### 4.1 平台首次完整安装包（`aegisvision-<VERSION>-platform-installer-linux-amd64.tar.gz`，约 430MB）
```text
aegisvision-<VERSION>-platform-installer/
├── install.sh                         # 薄壳：exec ./bin/aegisctl init "$@"
├── uninstall.sh                       # 薄壳：exec ./bin/aegisctl uninstall "$@"
├── README-INSTALL.md                  # 离线安装手册（单机 / 双机 HA / 跨机拆分基座）
├── manifest.json                      # 版本、Git SHA、各子包 SHA256
├── bin/
│   ├── aegisctl                       # 纯 Go 静态二进制（Linux amd64）
│   └── aegis-updater                  # 纯 Go 静态二进制（Linux amd64）
├── deploy/                            # 纯运行所需编排与脚本（无业务源码）
│   ├── cluster.yaml.example           # 声明式集群配置模板（含基座拆分示例）
│   ├── swarm/
│   │   ├── stack.infra.yml
│   │   ├── stack.app.yml
│   │   ├── stack.ha.yml
│   │   └── .env.example
│   ├── nginx/nginx.conf
│   ├── mediamtx/mediamtx.yml
│   ├── ha/keepalived/
│   └── scripts/
│       ├── upgrade.sh
│       └── install-updater.sh
└── bundles/
    ├── infra-images.tar.gz            # 8 个基座镜像（含 registry:3）
    └── aegisvision-<VERSION>-upgrade.tar.gz  # 内嵌当期应用升级包
```

### 4.2 平台轻量升级包（`aegisvision-<VERSION>-upgrade.tar.gz`，约 105MB）
- 保留既有顶层结构（`manifest.json`、`images.tar.gz`、`web-dist.tar.gz`），确保老版本 `upgrade.sh` 与 Web UI 上传完全兼容。
- 额外内嵌 `bin/aegis-updater`、`bin/aegisctl` 与 `deploy/swarm/*.yml`（`upgrade.sh` 升级时可自动同步编排文件至 `/opt/aegis/deploy/`，按需更新宿主机工具）。

### 4.3 算力节点一体包（`aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz`）
- 保留既有 `manifest.json` 与 `agent-images.tar.gz`（100% 兼容现有 Web UI 算力机批量远程升级与 `upgrade-agent.sh`）。
- 额外内嵌：
  - `install-agent.sh`（薄壳：`exec ./bin/aegisctl agent-install "$@"`）
  - `bin/aegisctl`、`bin/aegis-updater`
  - `deploy/agent/docker-compose.yml`、`deploy/agent/agent.yaml.example`
  - `deploy/scripts/upgrade-agent.sh`

---

## 5. `aegisctl` 命令与核心行为设计

安装目录统一标准化为 **`/opt/aegis/`**（脱离源码目录 `/opt/aegis/repo`）：
- `/opt/aegis/deploy/`（编排文件与运维脚本）
- `/opt/aegis/deploy/swarm/.env`（自动生成的生产配置）
- `/opt/aegis/deploy/cluster.yaml`（集群声明文件）
- `/opt/aegis/{web,state,backups,bundles,agent-upgrades}`
- `/usr/local/bin/aegisctl` 与 `/usr/local/bin/aegis-updater`

### 5.1 子命令矩阵

| 命令 | 使用场景 | 核心行为 |
| :--- | :--- | :--- |
| `aegisctl init` | 单机或 HA 主节点首次安装 | ① 环境预检（Docker/端口/磁盘≥10GB/内存）；② 支持 `--mode single\|ha-primary`、`--config cluster.yaml`、`--non-interactive` 或交互向导；③ 自动生成强随机密钥并写入 `.env`；④ 拷贝 `deploy/` 与二进制至 `/opt/aegis/` 和 `/usr/local/bin/`；⑤ 初始化 Swarm 与 `aegis-swarm-net`；⑥ 导入 `infra-images.tar.gz`（HA 模式下先起 `registry:3` 并将 8 个基座镜像推入 `<ip>:5000`）；⑦ 安装并启动 `aegis-updater.service`；⑧ 若未指定 `--defer-stacks`，部署 `aegis-infra`（含可选 `stack.infra.override.yml`）并调用 `upgrade.sh` 部署 `aegis-app`；⑨ 冒烟检查 `/healthz`，打印 Web 地址、初始密码及**从节点一键 `join` 命令**。 |
| `aegisctl deploy` | 多机拆分基座时，待从节点加入后正式拉起集群 | 读取 `/opt/aegis/deploy/cluster.yaml`（支持 `--config` 覆盖），根据 `infra.placement` 生成 `stack.infra.override.yml`，执行 `docker stack deploy -c stack.infra.yml -c stack.infra.override.yml aegis-infra`，再执行 `upgrade.sh` 滚动部署 `aegis-app` 并更新主节点 `aegis-updater` 的 `AEGIS_PEER_UPDATER_URLS`。 |
| `aegisctl join` | HA 从节点加入集群 | 参数：`--manager-ip`、`--join-token`、`--updater-token`、`--registry-port 5000`。自动写入 `/etc/docker/daemon.json`（保留既有字段，仅合并 `insecure-registries`）并重启 Docker → `docker swarm join` → 安装并启动从节点 `aegis-updater.service` → 校验本机 `/internal/updater/host-metrics`。 |
| `aegisctl agent-install` | 算力机首次一键安装 | 参数：`--platform-ip`、`--agent-token`、`--node-id`、`--variant cpu\|gpu`。导入 `agent-images.tar.gz` → 生成 `/opt/aegis/agent/agent.yaml` 与 `.env` → 安装算力机侧 `aegis-updater` → 启动 `docker compose up -d` → 校验 `aegis-agent` 与 `aegis-runtime` 容器健康。 |
| `aegisctl status` | 命令行快速巡检 | 输出 Swarm 节点、服务副本、中间件健康与 `aegis-updater` 状态。 |
| `aegisctl upgrade <bundle>` / `rollback` | 命令行升级 / 回滚 | 直接委托 `/opt/aegis/deploy/scripts/upgrade.sh`，与 Web UI 共享同一份状态与日志。 |
| `aegisctl uninstall` | 清理卸载（带二次确认 / `--yes`） | 停止 `aegis-app` / `aegis-infra` 栈、`aegis-updater` 服务；默认保留数据卷，传 `--purge-data` 才清理数据卷。 |

### 5.2 多机基座自由拆分机制（`cluster.yaml` + `stack.infra.override.yml`）

`stack.infra.yml` 保持 100% 单机向后兼容，新增 `${AEGIS_INFRA_REGISTRY:-}` 镜像前缀支持（单机为空，HA 模式下为 `192.168.0.114:5000/`，使任意节点都能从内部 `registry:3` 自动拉取对应基座镜像）。

在多机拆分基座场景下，用户在 `cluster.yaml` 中声明落点（支持按**主机名**或**节点标签**）：
```yaml
mode: ha-primary
advertise_ip: 192.168.0.114
http_port: 8088
registry_port: 5000
peer_updaters:
  - http://192.168.0.124:18090
infra:
  placement:
    postgres: node.role==manager
    redis: node.role==manager
    rabbitmq: node.role==manager
    minio: node.hostname==ubuntu-server
    mediamtx: node.hostname==ubuntu-server
    nginx: node.role==manager
```
1. VM1 执行 `./install.sh --mode ha-primary --defer-stacks`（先建 Swarm + 起 `registry:3` + 推基座镜像）；
2. VM2 执行 VM1 打印出的 `./install.sh join ...` 加入集群并启动从节点 `aegis-updater`；
3. VM1 编辑 `cluster.yaml`（或在交互向导中为每个基座选择目标节点）并执行 `aegisctl deploy`，`aegisctl` 自动生成 `stack.infra.override.yml` 将 PostgreSQL/Redis/RabbitMQ 精准调度至 VM1、MinIO/MediaMTX 精准调度至 VM2，且所有应用服务自动在双机 `2/2` 均衡分布。

---

## 6. Jenkins 流水线优化

在 `Jenkinsfile` 中新增参数 `PACK_INSTALLER`（布尔值，默认 `false`）：
- 新增静态编译步骤（复用 Go 缓存）：交叉编译 `aegisctl` 与 `aegis-updater` Linux amd64 二进制；
- 当 `PACK_INSTALLER=true` 时，调用 `deploy/scripts/pack-installer.sh`：
  - 若同一次构建已勾选 `PACK_INFRA` / `PACK_UPGRADE`，**直接复用** `dist-infra/aegisvision-infra-offline.tar.gz` 与 `dist-upgrade/aegisvision-<ver>-upgrade.tar.gz`，避免重复拉取或构建镜像；
  - 若未单独勾选，则内部按需构建并归档 `dist-installer/aegisvision-<VERSION>-platform-installer-linux-amd64.tar.gz` 与 `SHA256SUMS.txt`；
- `PACK_AGENT=true` 时，`pack-agent.sh` 自动将预编译的 `aegisctl`、`aegis-updater`、`install-agent.sh`、`deploy/agent/` 配置模板一并打入 `aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz`。
