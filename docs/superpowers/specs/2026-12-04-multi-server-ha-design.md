# AegisVision 多服务器高可用部署（方案 2）设计文档

> **日期**：2026-12-04（已修订：升级 `registry:3`、移除 PG 主从与 MinIO 自动备份、新增前端服务器运维监控页面）  
> **状态**：待评审  
> **适用范围**：AegisVision 离线内网交付（单机测试 → 2~N 台平台机 + N 台算力机平滑演进）

---

## 1. 背景与意图（Intent & Why）

AegisVision 当前已具备完善的“1 台平台机 + N 台算力机”运行与离线 Web 零停机升级能力，且后端 5 个 Go 平台服务在代码层已原生具备多副本与选主能力（`aegis-scheduler` 内置 Redis 分布式选主、`aegis-ingest` 内置 Redis 路由表与按实例指令投递、`aegis-api` / `aegis-ws` / `aegis-dispatcher` 均无状态）。

但平台基础设施编排、运维脚本与控制台可视化目前仍存在若干**单机假设**：
1. `deploy/swarm/stack.app.yml` 将中间件主机名写死为 Swarm 单机服务名（`postgres`、`redis`、`rabbitmq`、`minio`、`mediamtx`），副本数写死为 `1`，无法直接对接外部 HA 中间件或水平扩展到 2~N 台平台机；
2. `deploy/scripts/upgrade.sh` 的收敛校验硬编码 `replicas != "1/1"`，且只在本机 `docker load` 与本机切换 `/opt/aegis/web`，无法跨多台 Swarm 节点离线滚动升级；
3. 缺少入口高可用（Keepalived VIP）与内网私有镜像仓库（`registry:3`）；
4. 缺少面向管理员的**前端服务器运维监控页面**，无法在一个界面直观查看平台集群所有服务器状态（角色、在线状态、CPU/内存/磁盘）、全部平台/基座服务副本健康度、组件连通性与算力节点汇总；
5. `aegis-scheduler` 算力节点失联后的任务自动漂移与 `aegis-dispatcher` 跨机无本地录像卷时的 RTSP 回退录制尚缺显式 HA 场景回归测试。

本设计的目标是：**一步到位补齐多服务器高可用能力与平台服务器运维监控视图**——无论项目上线初期仅用 1~2 台服务器，还是后期扩展到 3~4+ 台平台机与多台 GPU 算力机，都复用**同一套代码、同一套离线安装包、同一套升级体系**。

---

## 2. 目标、非目标与反目标（Goals, Non-Goals, Anti-Goals）

### Goals（目标）
1. **应用层与入口层支持 2~N 台任意水平扩展**：Nginx（Keepalived VIP）+ 5 个 Go 服务支持 2、3、4+ 台服务器无缝扩缩容；`api`、`ws`、`ingest`、`dispatcher` 全双活/多活分担负载，`scheduler` 多副本自动选主（Active-Standby）。
2. **基座服务彻底解耦、可自由分配、可外接**：PostgreSQL、Redis、RabbitMQ、MinIO、MediaMTX 既可按节点标签自由分配在不同平台机上，也可零改代码直接对接客户机房已有的外部 HA 数据库/对象存储。
3. **离线内网跨机零停机升级**：底座包内置超轻量 **`registry:3`**（Distribution v3.0），`upgrade.sh` 在多机模式下自动 `load -> push` 内网仓库、同步全部入口机前端静态目录，并完成多副本 `order: start-first` 零停机滚动更新与回滚。
4. **前端服务器运维监控页面**：在控制台「系统治理」下新增**服务器运维**页面（`/system-ops/index`），零额外第三方监控依赖（不引入 Prometheus/Grafana），实时展示平台服务器状态、宿主机 CPU/内存/磁盘、Swarm 服务副本状态、基座组件健康检查及算力集群概览。
5. **算力层全自动故障漂移**：验证并固化 `aegis-scheduler` 在算力节点宕机/超时后自动将任务迁移至其他健康且显存充足的算力节点。
6. **100% 向下兼容单机部署**：现有单台 VM 部署与升级命令无需任何破坏性变更。

### Non-Goals（非目标）
- 本期**不实现** PostgreSQL 主从流复制编排，也**不实现** MinIO 自动定时备份与恢复脚本（仅保留 `stack.app.yml` 参数化以便随时对接外部 HA 数据库/存储）。
- 不引入 Kubernetes / K3s / Ceph / Prometheus / Grafana 等重型组件，保持离线内网极致轻量与易维护。

### Anti-Goals（反目标）
- 严禁破坏单机 `upgrade.sh` 升级流程或导致单机升级引入额外必填配置。
- 严禁任何公网 CDN 或在线下载依赖进入运行态与升级态（前端所有新增图标必须注册到 `offlineIcon.ts`）。
- 严禁在多机模式下因缺少本地 `/recordings` 卷导致 `aegis-dispatcher` 崩溃或丢弃报警视频任务。

---

## 3. 全局约束（Global Constraints）

1. **纯 Go 无 CGO**（`CGO_ENABLED=0`），所有 Go 改动必须通过 `go test ./...` 与 `CGO_ENABLED=0 go build ./cmd/...`。
2. **前后端分离，严禁 `go:embed` 前端**：前端构建产物由 Nginx 独立托管；所有新增界面文案必须同步维护 `web/locales/zh-CN.yaml` 与 `web/locales/en.yaml`，并通过 `pnpm --dir web typecheck && pnpm --dir web test:unit && pnpm --dir web build`。
3. **离线内网零外部依赖**：新增镜像 **`registry:3`** 必须纳入 `deploy/scripts/pack-infra-offline.sh` 与 `DOCKER_REGISTRY_MIRROR` 预拉回退逻辑。
4. **Shell 脚本与编排规范**：所有 `.sh`、`*.yml`、`*.conf` 必须使用 LF 行尾，所有 `.sh` 必须通过 `bash -n` 语法校验，遵守 `set -euo pipefail`。
5. **文档同步**：同步更新 `docs/design/03-deployment-and-ops.md`，涵盖拓扑、端口矩阵、多机初始化与故障演练手册。

---

## 4. 方案对比与决策（Approaches Considered）

| 维度 | 方案 1：3 节点真·零单点全基座集群 | 方案 2（**选定**）：应用/算力全 HA + 基座解耦可拆/可外接 |
| :--- | :--- | :--- |
| **最低平台机数量** | 3 台（强制奇数节点防脑裂） | **2 台即可**（且支持平滑扩到 3~4+ 台） |
| **应用层 + 算力层 HA** | 全自动 HA | **全自动 HA**（完全一致） |
| **基座层策略** | 容器内强行堆叠 PG HA + Redis Sentinel + RabbitMQ 3 节点 + MinIO 分布式 | 全部地址环境变量化，支持按标签自由分配或对接外部 HA 基座，本期不做 PG 主从与 MinIO 自动备份 |
| **离线内网运维风险** | 高（MQ 脑裂、分布式存储盘损坏恢复门槛极高） | **低**（清晰可控，配前端服务器运维监控页一目了然） |

---

## 5. 架构与详细设计

### 5.1 拓扑与流量分工（2~N 台平台机 + N 台算力机）

- **入口层（Keepalived VIP + Nginx）**：
  - 2~N 台入口机均运行 Nginx（Swarm `global` 或按 `node.labels.aegis_edge==true` 部署）与宿主机 `Keepalived`（支持单播 VRRP，兼容企业 VLAN/VMware）；
  - 平时外部流量进入持有 VIP 的主入口机 Nginx；主入口机断电或探活失败，VIP 在 3 秒内漂移至高优先级备机；
  - 未来并发更高时可在 N 台 Nginx 前接入硬件/软件 LB（LVS/HAProxy/F5）实现入口全多活。
- **应用层（Docker Swarm Overlay 负载均衡 + 弹性副本数）**：
  - 所有副本数由 `.env` 控制（单机默认 `1`，HA 模式默认 `2`，扩展到 3~4 台时按需调大）：
    - `AEGIS_API_REPLICAS`（多活）
    - `AEGIS_WS_REPLICAS`（多活，基于 Redis Pub/Sub 跨实例广播）
    - `AEGIS_INGEST_REPLICAS`（多活，基于 Redis `agent_route` 路由表精准投递）
    - `AEGIS_DISPATCHER_REPLICAS`（多活，基于 RabbitMQ 竞争消费）
    - `AEGIS_SCHEDULER_REPLICAS`（Active-Standby，基于 Redis 分布式锁选主）
- **基座层（按节点标签自由分配或外接）**：
  - `stack.app.yml` 中所有基座连接地址参数化：
    - `POSTGRES_HOST` / `POSTGRES_PORT`（默认 `postgres` / `5432`）
    - `REDIS_HOST` / `REDIS_PORT`（默认 `redis` / `6379`）
    - `RABBITMQ_HOST` / `RABBITMQ_PORT`（默认 `rabbitmq` / `5672`）
    - `S3_ENDPOINT`（默认 `http://minio:9000`）
    - `MEDIAMTX_API_URL`（默认 `http://mediamtx:9997`）、`MEDIAMTX_INTERNAL_RTSP_URL`（默认 `rtsp://mediamtx:8554`）
  - `deploy/swarm/stack.ha.yml` 作为 Swarm overlay 文件，提供：
    - 5 个 Go 服务的多副本与跨节点 `spread` 调度；
    - 内网轻量私有仓库服务 `registry`（**`image: registry:3`**，端口 `${AEGIS_REGISTRY_PORT:-5000}:5000`，持久化卷 `aegis_registry_data:/var/lib/registry`）；
    - 有状态基座的节点标签约束示例（`aegis_db=primary`、`aegis_media=true`、`aegis_registry=true`），允许在 2~N 台机器间自由分配。
- **算力层（N 台独立 GPU/CPU 机）**：
  - 统一配置 `AEGIS_INGEST_ADDR=<VIP>:9090`；
  - 任意算力机失联超过 `NodeTimeout`（默认 30s），`aegis-scheduler` 自动将其标为 `offline`，并将绑定的在线摄像头推理任务重调度至其他健康且显存充足的在线算力机。

### 5.2 跨节点离线零停机升级流程

当配置 `AEGIS_HA_ENABLED=true` 且 `AEGIS_REGISTRY=<registry-ip>:5000/` 时，`deploy/scripts/upgrade.sh` 执行：
1. 校验升级包 `manifest.json` 与 SHA256；
2. 本机 `docker load < images.tar.gz`；
3. 自动遍历 5 个 Go 服务镜像执行 `docker tag aegisvision/<svc>:<ver> ${AEGIS_REGISTRY}aegisvision/<svc>:<ver>` 并 `docker push` 到内网 `registry:3`；
4. 通过 `POSTGRES_HOST` 执行升级前本地/远程 `pg_dump` 保护性备份（若可用）与一次性 `migrate up`；
5. 执行 `docker stack deploy -c stack.app.yml -c stack.ha.yml aegis-app`（有 `AEGIS_REGISTRY` 时不传 `--resolve-image never`，让各节点自动从内网仓库拉取）；
6. `wait_stack_converged` 动态解析每个服务的 `RUNNING/DESIRED`（例如 `2/2`、`3/3`），确认全部副本收敛且未触发 rollback；
7. 本机原子切换 `/opt/aegis/web/current`，若配置了 `AEGIS_WEB_SYNC_HOSTS`（空格分隔的备入口机 IP 列表），自动通过 SSH 管道将 `web-dist.tar.gz` 传输至每台入口机并执行原子切换；
8. 回滚（`upgrade.sh --rollback [target_ver]`）同样支持多副本收敛与多入口机前端符号链接原子回切。

### 5.3 前端服务器运维监控页面设计

为让管理员在不登 SSH 终端的情况下掌握全部服务器与服务运行状态，新增**服务器运维**页面（路径 `/system-ops/index`，挂在「系统治理」菜单下，`roles: ["admin"]`）。

#### 后端采集与聚合接口（零外部依赖）
1. **宿主机 `aegis-updater` 新增只读端点**：`GET /internal/updater/cluster-status`（鉴权复用 `X-Updater-Token`）
   - **本机资源指标**（纯 Go 读取 Linux `/proc/stat`、`/proc/meminfo`、`/proc/uptime`、`syscall.Statfs("/")`；非 Linux 平台优雅降级返回零值）：`hostname`、`cpu_cores`、`cpu_usage_percent`、`mem_total_mb`、`mem_used_mb`、`mem_usage_percent`、`disk_total_gb`、`disk_used_gb`、`disk_usage_percent`、`uptime_seconds`、`load_avg_1m`。
   - **Docker Swarm 平台服务器列表**：调用 `docker node ls --format json` 与 `docker node inspect`，采集每台平台服务器的 `id`、`hostname`、`addr`、`role`（manager/worker）、`manager_status`（Leader/Reachable）、`status`（ready/down）、`availability`（active/drain）、`engine_version`、`cpu_cores`、`memory_mb`、`labels`。
   - **Swarm 平台与基座服务副本状态**：调用 `docker service ls --format json`，采集 `aegis-app_*` 与 `aegis-infra_*` 全部服务的 `name`、`mode`、`replicas_running`、`replicas_desired`、`image`、`healthy`（`running == desired && desired > 0`）。
   - **多平台机实时资源聚合（可选）**：支持环境变量 `AEGIS_PEER_UPDATER_URLS`（逗号分隔的其他平台机 `aegis-updater` 地址），若配置则并发拉取各平台机实时 CPU/内存/磁盘并按 `hostname`/`addr` 合并进对应节点；未配置时本机显示实时资源，其他 Swarm 节点显示规格与 Ready/Down 状态。
2. **`aegis-api` 新增管理员接口**：`GET /api/v1/system/cluster-status`（`adminOnly`）
   - 聚合返回：
     - `collected_at`
     - `updater_connected`（布尔值，若未配置 `AEGIS_UPDATER_URL` 优雅降级，不报错）
     - `host`（当前主管理节点实时资源）
     - `swarm_nodes`（全部平台服务器列表 + 合并后的实时资源）
     - `swarm_services`（全部平台服务 & 基座服务副本健康列表）
     - `components`（复用现有 PG / Redis / RabbitMQ / MinIO / MediaMTX 连通性检查）
     - `compute_summary`（从 `agent_nodes` 表汇总算力节点总数、在线数、离线数、总/已用显存，以及各算力节点简要状态，支持一键跳转 `/nodes/index`）。

#### 前端页面布局（`web/src/views/system-ops/index.vue`）
- **顶部操作栏**：标题、最近刷新时间、自动刷新开关（默认每 10 秒轮询，可手动切换关闭）+ 立即刷新按钮。
- **第 1 行 KPI 概览卡片（4 张）**：
  1. 平台服务器（在线 / 总数，显示 Swarm 模式）
  2. 服务副本健康度（健康服务数 / 总服务数，异常标红）
  3. 核心基座组件（正常 / 异常数）
  4. 算力集群节点（在线 / 总数，点击可跳算力节点页）
- **第 2 行：平台服务器状态表格（Swarm Nodes）**：
  - 列：主机名 & IP、角色（Manager Leader / Manager / Worker）、状态标签（Ready / Down）、节点标签（如 `aegis_db=primary`、`aegis_media=true`）、CPU 核数 & 实时使用率进度条、内存总量 & 使用率进度条、磁盘使用率进度条、运行时长。
- **第 3 行：左右双栏（或上下分组）**：
  - **Swarm 服务副本状态表**：按「应用服务（`aegis-app`）」与「基座服务（`aegis-infra`）」分组展示服务名、当前镜像/版本、副本数（`2/2` 绿色、`1/2` 黄色、`0/2` 红色）。
  - **基座组件连通性 + 算力节点简报**：展示 PostgreSQL / Redis / RabbitMQ / MinIO / MediaMTX 实时探活延迟与状态，以及算力节点在线列表（CPU/内存/显存进度条）。
- **国际化与离线图标**：所有文案同步写入 `web/locales/zh-CN.yaml` 与 `web/locales/en.yaml`，新图标注册到 `web/src/components/ReIcon/src/offlineIcon.ts`。

### 5.4 代码层 HA 边界加固

1. **`aegis-scheduler` 故障漂移**：核验并补充单元测试 `TestReconciler_FailoverMigratesTaskWhenNodeTimesOut`，覆盖节点 A 心跳超时 → 标为 `offline` → 任务自动迁移至健康节点 B 下发 `UpsertPipeline`。
2. **`aegis-dispatcher` 跨机录像回退**：核验并补充单元测试 `TestFFmpegClipGenerator_UsesRTSPWhenRecordingsDirMissing`，覆盖本地 `RecordingsDir` 不存在时干净回退 RTSP 实时流切片录制。

---

## 6. 故障切换验收矩阵

| 场景 | 预期结果 | 恢复时间目标（RTO） |
| :--- | :--- | :--- |
| 某台 GPU 算力机断电 | `aegis-scheduler` 自动将其标为 offline 并迁移任务到健康节点 | ≤ 45 秒（自动） |
| 某台平台机 Go 服务进程崩溃 / 滚动升级 | Swarm 多副本接管，API / WS / 告警零丢包 | 0 秒（自动） |
| 主入口机 Nginx 停止或整机断电 | Keepalived VIP 漂移至备入口机 | ≤ 5 秒（自动） |
| 主 `aegis-scheduler` 崩溃 | 备 `aegis-scheduler` 抢占 Redis 锁接管调度 | ≤ 15 秒（自动） |
| 管理员查看集群健康 | 打开「系统治理 → 服务器运维」实时查看全部平台机、服务副本、基座与算力状态 | 实时（10s 自动刷新） |
