# 部署架构、中间件配置与运维手册

本文档覆盖 **Docker Compose（含离线内网交付）** 与 **裸机部署（Linux/Windows）** 两套完整部署形态，以及 Nginx、MediaMTX 与多实例水平扩容配置规范。

---

## 1. 服务进程与端口规划（平台侧 & 算力机侧）

### 1.1 平台服务器（对外仅需暴露 Nginx 入口与 MediaMTX 媒体/信令端口）
| 组件 | 角色 | 默认内部端口 | 是否需对前端浏览器开放 |
| :--- | :--- | :--- | :---: |
| **`nginx`** | 前端静态页托管 + 统一反代 | `80` / `443` | ✅ 统一入口 |
| **`mediamtx`** | RTSP 中继 & WebRTC/LL-HLS 媒体 | `8554` (RTSP)、`8889` (WHEP)、`8888` (LL-HLS)、`8189` (UDP/TCP Mux)、`9997` (Control API 仅内网) | 仅 `8189` (WebRTC 媒体流)；WHEP/LL-HLS 均经 Nginx `/whep/`、`/hls/` 反代；`8554` 仅对算力机开放 |
| **`aegis-api`** | 控制面 REST API / RBAC / 鉴权 / 证据代理 | `8081` | ❌（经 Nginx `/api/` 反代） |
| **`aegis-ws`** | 浏览器 WebSocket 实时推送网关 | `8082` | ❌（经 Nginx `/ws/` 反代） |
| **`aegis-ingest`** | Agent 主动 gRPC 接入 + 规则引擎 | `9090` (gRPC) | 仅对算力机 `aegis-agent` 开放 |
| **`aegis-scheduler`** | 全局调度器与租约大脑 | `8083` (健康/监控) | ❌（纯内部进程） |
| **`aegis-dispatcher`** | 报警分发 + 短视频证据异步录制 | `8084` (健康/监控) | ❌（纯内部进程） |
| **`postgres`** | 主数据库 | `5432` | ❌（纯内部） |
| **`rabbitmq`** | 持久化消息队列 | `5672` (AMQP)、`15672` (管理台仅运维) | ❌（纯内部） |
| **`redis`** | 缓存 + Pub/Sub + 选主锁 | `6379` | ❌（纯内部） |
| **`minio`** | S3 兼容证据对象存储 | `9000` (S3 API)、`9001` (控制台仅运维) | ❌（证据经 Nginx→`aegis-api` 签名代理访问） |

### 1.2 计算主机（1 ~ N 台独立 GPU/算力服务器）
| 组件 | 角色 | 端口需求 |
| :--- | :--- | :--- |
| **`aegis-agent`** | 纯 Go 节点代理 | 主动出站连平台 `aegis-ingest:9090` (gRPC)，无需入站端口 |
| **Python Runtime (0~N)** | 按 `runtime_key` 由 Agent 启停的推理进程 | 仅监听本机 Unix Socket 或 `127.0.0.1` 临时端口；出站拉取 `mediamtx:8554` 授权 RTSP 流 |

---

## 2. Nginx 统一配置规范（前后端完全分离）

Nginx 承担四项核心职责：① 托管 `Vue Pure Admin` 构建产物 `dist/`；② 反代 `/api/` 至 `aegis-api` 集群；③ 反代 `/ws/` 至 `aegis-ws` 集群（透传 WebSocket Upgrade）；④ 反代 `/whep/` 与 `/hls/` 至 MediaMTX（以及按需终结 HTTPS/WSS）。

关键配置约定：
```nginx
upstream aegis_api_pool {
    server aegis-api:8081;
    # 多实例直接追加 server 行
}

upstream aegis_ws_pool {
    server aegis-ws:8082;
}

server {
    listen 80;
    server_name _;

    root /usr/share/nginx/html;
    index index.html;

    # 前端 SPA 静态托管与路由回落
    location / {
        try_files $uri $uri/ /index.html;
    }

    # 静态资源长缓存
    location /assets/ {
        expires 30d;
        add_header Cache-Control "public, immutable";
    }

    # 控制面 REST API 与 S3 签名证据流式代理（支持 MP4 Range 拖拽）
    location /api/ {
        proxy_pass http://aegis_api_pool;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_buffering off; # 保证大图片/MP4 Range 流式零缓冲透传
    }

    # 浏览器实时 WebSocket 网关
    location /ws/ {
        proxy_pass http://aegis_ws_pool;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
    }

    # MediaMTX WebRTC WHEP 信令反代
    location /whep/ {
        proxy_pass http://mediamtx:8889/;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
    }

    # MediaMTX LL-HLS (fMP4) 兼容防抖预览反代
    location /hls/ {
        proxy_pass http://mediamtx:8888/;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_buffering off;
    }
}
```
> 注意：若内网启用 HTTPS/WSS，只需在此 `server` 块配内部 CA 证书开启 `listen 443 ssl`，后端 Go 进程、MediaMTX 与前端代码均零修改。

---

## 3. MediaMTX 关键配置规范

- **Control API**：开启 `api: yes`（仅绑定内网 `9997`），由 `aegis-scheduler` 自动同步摄像头路径（主码流 `cam_<id>`、可选子码流 `cam_<id>_sub`，并默认下发 `rtspTransport: tcp` 防止拉源丢包）。
- **低延迟 WebRTC + LL-HLS 双协议预览**：
  - WebRTC 默认极速模式：开启 `webrtc: yes`、`webrtcAddress: :8889`，单端口复用 `webrtcLocalUDPAddress: :8189` + TCP 兜底 `webrtcLocalTCPAddress: :8189`，配置 `webrtcAdditionalHosts: [<平台内网固定IP>]`。
  - LL-HLS 防抖兼容模式：开启 `hls: yes`、`hlsAddress: :8888`、`hlsVariant: lowLatency`（纯内存 fMP4 封装、零转码、`hlsPartDuration: 200ms`），供含 H.264 B 帧或 H.265 的存量摄像头在前端一键切换防抖播放。
- **外部统一鉴权**：
  - 配置 `authMethod: http`、`authHTTPAddress: http://aegis-api:8081/internal/mediamtx/auth`
  - 区分前端 WebRTC/LL-HLS 播放 Token（`stream:play:<token>`）与 Runtime 授权 RTSP 拉流 Token（`stream:pull:<token>`），未授权请求一律拒绝。
- **短期环形录像缓冲（支持报警前 5 秒短视频证据）**：
  - 对于开启 `record_video=true` 的摄像头，在 MediaMTX 对应路径启用极轻量的短期分段录像（如 `recordFormat: fmp4`、`recordSegmentDuration: 5s`、`recordDeleteAfter: 2m`，直接写内存盘/临时盘），使 `aegis-dispatcher` 在报警发生后可通过 `ffmpeg -c copy` 极速无损拼出“报警前 N 秒 + 报警后 M 秒”的 MP4 证据上传至 S3，CPU 开销接近于零。

---

## 4. Docker Compose 与离线内网交付

- **平台侧**：`deploy/docker/docker-compose.yml` 编排 11 个服务（`nginx`、`aegis-api`、`aegis-scheduler`、`aegis-ingest`、`aegis-ws`、`aegis-dispatcher`、`mediamtx`、`postgres`、`rabbitmq`、`redis`、`minio`），支持通过 `--scale aegis-api=2 --scale aegis-ws=2 --scale aegis-dispatcher=2` 一键横向扩容。
- **算力机侧**：`deploy/agent/docker-compose.yml` 独立部署 `aegis-agent`（并挂载本机 Python Runtime 环境与 NVIDIA GPU `--gpus all`）。
- **离线交付流程**：
  1. 在有网构建机编译前端 `dist/` 与 Go 镜像，执行 `docker save` 导出全部基础镜像与业务镜像为 `.tar` 压缩包；
  2. 拷贝至工厂内网服务器执行 `docker load -i ...` 导入；
  3. 修改 `.env`（内网 IP、数据库/RabbitMQ/MinIO/JWT 密钥）后执行 `docker compose up -d` 即可全离线运行。

---

## 5. 裸机部署指南（Linux systemd / Windows 服务）

针对现场禁用 Docker 的工业服务器/工控机：
1. **中间件安装**：按目标 OS 安装 PostgreSQL 16、RabbitMQ 3.13+、Redis 7+、MinIO、Nginx、MediaMTX 与 `ffmpeg`（平台侧按需）。
2. **前端部署**：将 `web/dist/` 拷至 Nginx 站点目录并应用标准 `nginx.conf` 模板。
3. **Go 服务部署**：
   - 执行统一构建脚本产出 6 个无依赖可执行文件：`aegis-api`、`aegis-scheduler`、`aegis-ingest`、`aegis-ws`、`aegis-dispatcher`（平台机），以及 `aegis-agent`（算力机）；
   - 先执行一次数据库迁移命令 `aegis-api migrate up` 初始化/升级 PostgreSQL 表结构；
   - 通过同一份 `config.yaml`（配合环境变量覆盖敏感密钥）分别以 `systemd` unit（Linux）或 Windows Service（如 NSSM / `sc`）托管启动，配置 `Restart=always` 自动拉起。

---

## 6. 多实例水平扩容与高可用运行手册

| 扩容对象 | 扩容方式 | 高可用与防脑裂要点 |
| :--- | :--- | :--- |
| `aegis-api` | 直接加实例并加入 Nginx `upstream` | 无状态；JWT 与流 Token 均在 Redis 共享 |
| `aegis-ws` | 直接加实例并加入 Nginx `upstream` | 无状态；全部实例订阅相同 Redis Pub/Sub 频道 |
| `aegis-dispatcher` | 直接加实例连同一 RabbitMQ | AMQP 竞争消费 + 手动 ACK，实例崩溃未确认消息自动重投 |
| `aegis-scheduler` | 部署 2 个实例（1 主 1 备） | 争抢 Redis 分布式锁 `scheduler:leader`（TTL 10s，每 3s 续约），主节点宕机 10s 内备节点自动接管 |
| `aegis-ingest` | 部署多实例 + gRPC L4 负载均衡（Nginx Stream / HAProxy） | Agent 连入任一实例后在 Redis 写入 `agent:route:<node_id> -> ingest_instance_id`，`aegis-scheduler` 经 RabbitMQ 定向发指令到该实例 |
| `aegis-agent` | 新增计算主机并部署 1 个 Agent | 主动连平台自动注册上线；整机掉线超过心跳阈值（15s）后，`aegis-scheduler` 自动将其承载任务迁移至其他具备对应 `runtime_key` 的健康主机 |


---

## 附录：单常驻 Unified Operator Runtime 计算节点部署说明

- 每台计算节点仅部署 **1 个 `aegis-agent`**（纯 Go）+ **1 个常驻 `Unified Operator Runtime`**（`python -m aegis_runtime`，默认监听本机 `127.0.0.1:50051`），统一共享宿主机 CUDA/ONNX/TensorRT 运行环境，不再按 `runtime_key` 启停多进程。
- 算子包（`.aegisop.tar.gz`）通过 `aegis-api` 签名代理下载至 `aegis-agent` 本地缓存目录（SHA-256 校验 + 路径穿越防卫），再通过 gRPC `LoadOperator` 加载到常驻 Runtime 独立命名空间 `aegis_op_<version_id>`。
- 若常驻 Runtime 意外重启，`aegis-agent` 自动重放当前已部署算子与活跃摄像头 DAG 管道，实现无感自愈。
- 前端依赖（含 `@vue-flow/core`、`@vue-flow/background`、`@vue-flow/controls`）全部通过 Vite 本地打包至 `web/dist/`，零外网 CDN 依赖。

---

## 附录 B：内网无感在线更新与版本治理（Docker Swarm 单机模式）

针对**无公网、纯内网、无现场 CI/CD** 的交付场景，平台提供基于单机 Docker Swarm + 增量离线升级包的零停机升级方案：

1. **统一版本号（单一真源）**：仓库根目录 `VERSION` 文件（初始 `0.1.0`）驱动 Go 6 个服务（`-ldflags` 注入 `Version / GitCommit / BuildTime`，支持 `-version` 参数与 `GET /api/v1/system/version` + `X-Aegis-Version` 响应头）、前端 Vite 构建（注入 `__APP_INFO__` 并生成 `dist/version.json`）以及 `aegis-runtime` 与 Docker 镜像标签（`${AEGIS_REGISTRY:-}aegisvision/<svc>:${AEGIS_VERSION}`）。
2. **底座与业务拆离**：
   - 持久底座 `deploy/swarm/stack.infra.yml`（PostgreSQL、Redis、RabbitMQ、MinIO、MediaMTX、Nginx）日常发版**不重启**，保障监控大屏 WebRTC 视频流不断线；
   - 业务应用 `deploy/swarm/stack.app.yml`（5 个 Go 服务）配置 `order: start-first` + `/readyz` 健康检查 + `failure_action: rollback` + `stop_grace_period: 15s`，先启新容器探活通过后再切流优雅停旧。
3. **前端原子热切与新版本提示**：
   - Nginx 挂载宿主机 `${AEGIS_WEB_ROOT}/current` 原子软链，对 `index.html` 与 `version.json` 禁用缓存；
   - `deploy/scripts/upgrade.sh` 切换软链时保留上一版 `static/` 哈希 chunk 防老页面 404；前端后台检测 `/version.json` 变化并弹出非侵入式刷新提示。
4. **打包与现场升级命令**：
   - 公司侧打包增量升级包（仅含 5 个 Go 镜像 + `web-dist.tar.gz` + `manifest.json`）：`./deploy/scripts/pack-upgrade.sh`
   - 现场首次初始化底座：`./deploy/scripts/upgrade.sh --init-infra [aegisvision-infra-offline.tar.gz]`
   - 现场无感升级：`./deploy/scripts/upgrade.sh aegisvision-<version>-upgrade.tar.gz`（含 SHA256 校验、`pg_dump` 备份、一次性 DB 迁移、Swarm 滚动收敛、前端软链原子切换）
   - 现场一键无感回滚：`./deploy/scripts/upgrade.sh --rollback [target_version]`
5. **Web 端可视化在线升级（宿主机伴生守护进程 `aegis-updater`）**：
   - 严禁向业务容器暴露 `/var/run/docker.sock`；如需管理员在浏览器完成离线升级包上传、无感滚动升级与历史版本一键回滚，在宿主机执行 `sudo ./deploy/scripts/install-updater.sh` 安装纯 Go 守护进程 `aegis-updater`（`systemd` 托管，默认监听 `:18090`，强制 `X-Updater-Token` 常量时间校验）；
   - `aegis-api` 提供管理员专属（`RoleAdmin`）代理接口 `/api/v1/system/upgrade/{status,upload,bundles/:filename,apply,rollback}`，Nginx 为 `/api/v1/system/upgrade/upload` 开启 2GB 无缓冲流式上传；
   - 升级执行完全异步托管在宿主机 `aegis-updater` 中，即使 `aegis-api` 在 Swarm 滚动期间平滑替换，升级任务与日志不中断，前端（`/system-upgrade/index`）自动静默重连轮询进度。
6. **算力节点（`aegis-agent` + `aegis-runtime`）批量远程升级**：
   - 在「系统在线升级 → 算力节点批量升级」Tab 上传由 `pack-agent.sh` 生成的 `aegisvision-agent-<version>-<cpu|gpu>.tar.gz` 离线包（校验 `manifest.json` 并持久化至 MinIO/S3），勾选 1~N 台在线算力节点与策略（串行逐台滚动 / 并行）；
   - 平台经现有 gRPC 双向控制流下发 `UpgradeNodeCommand`（附带 HMAC 签名下载链接与 SHA256），算力机 `aegis-agent` 流式下载校验落盘至 `/var/lib/aegis/upgrades` 后，调用算力机宿主机 `aegis-updater` 的 `/internal/updater/apply-node` 执行 `deploy/scripts/upgrade-agent.sh`（`docker load` + `docker compose up -d`）；
   - 重启后新版 `aegis-agent` 与 `aegis-runtime` 自动重连上报新版本号并无感重放已部署算子与摄像头任务，无需在平台侧保存任何 SSH 凭据。

---

## 附录 C：多服务器高可用部署与运维手册（2~N 台平台机 + N 台算力机）

本方案与单机部署共用同一套代码与离线升级包，支持从 1 台平台机平滑演进至 2、3、4+ 台平台机与 N 台算力机，并内置只读「服务器运维监控」页面（`/system-ops/index`）。

### 1. 支持的拓扑与 Swarm Manager 原则
- **应用与入口层（支持 2~N 台水平扩展）**：
  - `Nginx`（Keepalived VIP 主备或外部 LB 多活）+ 5 个 Go 服务（`aegis-api`、`aegis-ws`、`aegis-ingest`、`aegis-dispatcher` 多活负载均衡；`aegis-scheduler` 多副本基于 Redis 锁自动 Active-Standby 选主）。
  - Docker Swarm Manager 数量遵循奇数原则：2 台时 1 Manager + 1 Worker；3 台时 3 Manager；4 台时 3 Manager + 1 Worker。
- **基座服务自由分配 / 外接外部 HA 集群**：
  - `deploy/swarm/stack.app.yml` 已将 `POSTGRES_HOST`、`REDIS_HOST`、`RABBITMQ_HOST`、`S3_ENDPOINT`、`MEDIAMTX_API_URL`、`MEDIAMTX_INTERNAL_RTSP_URL` 全部参数化；
  - 既可通过 `.env` 直接对接客户机房已有的高可用数据库/对象存储，也可在 2 台平台机间通过 Swarm 节点标签自由固定分配（推荐：节点 1 跑 `PostgreSQL + Redis + RabbitMQ + registry:3`，节点 2 跑 `MinIO + MediaMTX`）。
- **算力层（N 台独立 GPU/CPU 机）**：
  - 全部算力机 `.env` 将 `AEGIS_INGEST_ADDR` 指向平台统一 VIP（`<VIP>:9090`）；
  - 任意算力机失联超过 `NodeTimeout`（默认 30s），`aegis-scheduler` 自动将其标为 `offline` 并将摄像头推理任务漂移至其他在线且显存充足的算力机。

### 2. 防火墙端口矩阵

| 端口 / 协议 | 用途 | 放通方向 |
| :--- | :--- | :--- |
| `80/tcp` (或 `443/tcp`) | Web / API / WS / WHEP 统一入口（经 VIP） | 客户端浏览器 → 平台入口机 |
| `9090/tcp` | `aegis-ingest` gRPC 双向流（经 VIP） | 算力机 → 平台机 |
| `8554/tcp`、`8189/tcp+udp` | MediaMTX RTSP 拉流与 WebRTC ICE 媒体端口 | 算力机 / 浏览器 → 流媒体机 |
| `2377/tcp`、`7946/tcp+udp`、`4789/udp` | Docker Swarm 控制面与 Overlay 网络 | 平台机之间内网互通 |
| `IP Protocol 112 (VRRP)` | Keepalived VIP 心跳（单播兼容） | 平台入口机之间内网互通 |
| `5000/tcp` | 内网私有镜像仓库 `registry:3` | 平台机之间内网互通 |
| `18090/tcp` | 宿主机 `aegis-updater`（强制 `X-Updater-Token`） | 平台 `aegis-api` / 主管理机 → 宿主机 |

### 3. 多机离线初始化与跨机零停机升级步骤
1. **导入底座包（含 `registry:3`）**：在所有平台机加载由 `pack-infra-offline.sh` 生成的 `aegisvision-infra-offline.tar.gz`，在主管理机执行 `docker swarm init`，其余平台机 `docker swarm join`。
2. **配置 Keepalived VIP**：将 `deploy/ha/keepalived/check_aegis_edge.sh` 与 `keepalived-master.conf.example` / `keepalived-backup.conf.example` 拷贝至各入口机 `/etc/keepalived/`，替换网卡名、本机 IP、对端 IP 与 VIP 并启动 `keepalived`。
3. **配置 `.env` 启用 HA 模式**：
   ```env
   AEGIS_HA_ENABLED=true
   AEGIS_REGISTRY=192.168.10.11:5000/
   AEGIS_PUBLIC_BASE_URL=http://192.168.10.100
   MEDIAMTX_WEBRTC_ADDITIONAL_HOST=192.168.10.100
   AEGIS_API_REPLICAS=2
   AEGIS_SCHEDULER_REPLICAS=2
   AEGIS_INGEST_REPLICAS=2
   AEGIS_WS_REPLICAS=2
   AEGIS_DISPATCHER_REPLICAS=2
   AEGIS_WEB_SYNC_HOSTS="192.168.10.12"
   AEGIS_PEER_UPDATER_URLS="http://192.168.10.12:18090"
   ```
   （各节点 `/etc/docker/daemon.json` 需将 `192.168.10.11:5000` 加入 `insecure-registries`。）
4. **跨机零停机升级与回滚**：
   - 在主管理机执行 `./deploy/scripts/upgrade.sh aegisvision-<ver>-upgrade.tar.gz`（或通过 Web 端「系统在线升级」触发），脚本自动完成 `docker load` → 推送内网 `registry:3` → `stack.app.yml + stack.ha.yml` 多副本滚动收敛（动态校验 `N/M`）→ 本机及 `AEGIS_WEB_SYNC_HOSTS` 所有入口机原子切换前端目录。
   - 回滚执行 `./deploy/scripts/upgrade.sh --rollback [target_ver]`，同样同步回切所有入口机。

### 4. 服务器运维监控（`/system-ops/index`）与故障演练清单
- 管理员登录控制台进入 **「系统治理 → 服务器运维监控」**，可只读查看：
  - 全部平台 Swarm 节点角色（Leader / Manager / Worker）、Ready/Down 状态、节点标签、CPU / 内存 / 磁盘使用率与运行时长；
  - `aegis-app` 与 `aegis-infra` 各服务实时副本健康度（`2/2` / `1/2` / `0/2`）与镜像版本；
  - 核心基座连通性延迟与算力节点在线汇总（每 10 秒自动刷新）。
- **验收演练建议**：
  1. 停止任一算力机容器 → 确认 45 秒内 `/system-ops/index` 与 `/nodes/index` 标记其 offline 且摄像头任务自动迁移到另一台健康算力机；
  2. 停止主入口机 Nginx → 确认 5 秒内 VIP 漂移至备入口机，Web 与 API 正常访问；
  3. 停止某一台平台机上的 `aegis-api` 或 `aegis-scheduler` 容器 → 确认服务无中断且副本自动拉起。

---

## 附录 D：离线首次安装包与 `aegisctl` 运维脚手架交付指南

Jenkins 支持直接构建 **3 类脱离源码仓库的离线交付包**（客户 Linux 主机仅需预装 Docker Engine）：

| 交付包 | Jenkins 参数 | 用途 |
| :--- | :--- | :--- |
| `aegisvision-<ver>-platform-installer-linux-amd64.tar.gz` | `PACK_INSTALLER=true` | 平台首次完整安装（含 `aegisctl`、`aegis-updater`、全部编排脚本、基座镜像与当期应用升级包） |
| `aegisvision-<ver>-upgrade.tar.gz` | `PACK_UPGRADE=true` | 已上线现场的轻量零中断升级（Web UI 上传或 `aegisctl upgrade`） |
| `aegisvision-agent-<ver>-<cpu\|gpu>.tar.gz` | `PACK_AGENT=true` | 算力机一包两用（新机 `./install-agent.sh` 首次安装 + 老机 Web UI 批量远程升级） |

### 1. 单机一键安装
```bash
tar -xzf aegisvision-0.1.5-platform-installer-linux-amd64.tar.gz
cd aegisvision-0.1.5-platform-installer
sudo ./install.sh --mode single --advertise-ip 192.168.0.114 --http-port 8088 --non-interactive
```

### 2. 双机 HA + 基座自由拆分（如 VM1 跑 DB/MQ/Redis，VM2 跑 MinIO/MediaMTX）
1. **VM1（主管理节点）**：先初始化 Swarm、启动 `registry:3` 并推送全部基座镜像，暂缓启动业务栈：
   ```bash
   sudo ./install.sh --mode ha-primary --advertise-ip 192.168.0.114 --defer-stacks --non-interactive
   ```
2. **VM2（从节点）**：拷贝同一份安装包，执行 VM1 打印出的 `join` 命令（自动合并 `daemon.json`、加入 Swarm、安装从节点 `aegis-updater`）：
   ```bash
   sudo ./bin/aegisctl join --manager-ip 192.168.0.114 --join-token <TOKEN> --updater-token <UPDATER_TOKEN>
   ```
3. **VM1 按需分配基座落点并拉起集群**：编辑 `/opt/aegis/deploy/cluster.yaml`（参考 `deploy/cluster.yaml.example`，指定 `infra.placement` 与 `peer_updaters`），执行：
   ```bash
   sudo ./bin/aegisctl deploy --config /opt/aegis/deploy/cluster.yaml
   ```

### 3. 算力机首次一键安装
```bash
tar -xzf aegisvision-agent-0.1.5-cpu.tar.gz
sudo ./install-agent.sh --platform-ip 192.168.0.114 --agent-token <AGENT_TOKEN> --node-id compute-01
```




---

## 附录 E：VictoriaLogs + Vector 集中日志与轮转运维

- **零额外对外端口**：`aegis-infra_victorialogs` 仅监听 `aegis-net:9428`，不映射宿主机端口；浏览器经 Nginx `/ops-logs/`（`admin` Cookie 鉴权）访问内置 `vmui`，算力节点经 Nginx `/internal/logs/insert/jsonline`（`X-Agent-Token` 鉴权）回传日志。
- **基座分机调度**：`cluster.yaml` 支持 `infra.placement.victorialogs` 指定调度节点；`aegisctl logs victorialogs` / `aegisctl logs vector` 可直接查看其日志。
- **在线策略调整**：在 Web「平台运维 → 日志中心 → 日志策略配置」修改保留天数、磁盘上限等 7 项参数后，`aegis-updater` 自动更新 `.env` 并滚动更新 `aegis-infra_victorialogs`（约 1~2s，期间 Vector 缓冲不丢日志）。
- **Docker 日志轮转**：全部平台与算力容器统一采用 `json-file`（`max-size: 50m`, `max-file: 5`, `compress: true`, `mode: non-blocking`, `max-buffer-size: 4m`）。
