# AegisVision — 系统架构与设计总纲

本文档是 **AegisVision** 的顶层工程设计总纲，汇总核心架构决策、单常驻算子 Runtime + 单摄像头 DAG 管道架构、进程拓扑、关键链路与扩展机制；数据库 DDL、完整 Protobuf/API 协议、Go 编码规范及部署配置详见 `docs/design/` 与 `docs/superpowers/specs/` 下的专题文档。

---

## 1. 核心设计原则

1. **流媒体与推理旁路解耦（方案 A）**：摄像头 RTSP 由 MediaMTX 统一收口（强制 TCP 拉源防丢包），浏览器默认经 WebRTC (WHEP) 免转码拉取原始低延迟画面（200~500ms），并支持一键切换至 MediaMTX 原生 **LL-HLS (fMP4)** 兼容防抖模式；计算节点始终经授权内部 RTSP（50~150ms）直连拉流，前端通过透明 Canvas 2D 实时叠加检测框与 ROI，避免服务端烧录画框重编码。
2. **单常驻统一算子 Runtime + 单摄像头共享解码 DAG 管道**：
   - 每台计算节点仅部署 1 个纯 Go `aegis-agent` 与 **1 个常驻 Python Unified Operator Runtime**（统一 CUDA/ONNX/TensorRT 依赖环境，彻底消除多 Runtime 进程 CUDA 版本冲突与显存碎片）；
   - 算法不再绑定 `runtime_key`，而是抽象为标准化的三类算子包（**基础算法 `base_ai`**、**专项识别 `task_ai`**、**逻辑融合 `logic`**），以 `.aegisop.tar.gz` 形式通过 ObjectStorage（MinIO/S3 或本地存储）存储，并经 HMAC 签名 URL 按需分发缓存至算力节点；
   - 算子在 `operator.yaml` 中自描述 `params_schema`，前端自动渲染中英双语表单（零手写 JSON），支持按摄像头独立调参；
   - 同一路摄像头的所有检测行为合并为 **单路共享解码 DAG 管道**（`StreamPool` 仅拉流解码一次，共享 `FrameContext`），标准模式自动去重合并共享基础算子（如 `person_det`、`vehicle_det`），高级模式支持 `@vue-flow/core` 自由编排，并支持单摄像头管道 6 步原子零中断热更新。
3. **实时链路与可靠链路严格分流**：
   - 高频瞬态检测框（用于前端实时画框）：`aegis-agent` 内存直发（不落盘）→ `aegis-ingest` → **Redis Pub/Sub** → `aegis-ws` → 浏览器（慢客户端丢旧保新）；
   - 异常事件、抓拍存证与联动报警：`aegis-agent` 断网本地 SQLite/WAL 落盘续传（带 `event_id` 幂等去重）→ `aegis-ingest` 同步上传图片至 **S3/MinIO** 并落库 PostgreSQL → **RabbitMQ** 持久化队列 + DLX 指数退避重试 → `aegis-dispatcher` 异步投递外部通知与异步录制短视频 MP4 证据。
4. **前后端分离、离线内网零 CDN**：前端 `web/` 由 **Nginx** 独立托管与统一反代，禁止内嵌进 Go 二进制，所有依赖（含 `@vue-flow/core`）全部本地 Vite 打包。

---

## 2. 进程拓扑与职责划分

### 2.1 Go 平台后端（5 个独立进程，同一 `backend/` Go Module）
| 进程名 | 扩展与高可用模式 | 核心职责 |
| :--- | :--- | :--- |
| **`aegis-api`** | 多实例无状态（Nginx 负载均衡） | REST API（用户/RBAC、算子包 `.aegisop.tar.gz` 上传与版本管理、行为模板、摄像头/ROI/规则/DAG 管道编译与校验、节点算子部署/卸载/兼容性检查、报警中心、统计分析、误报样本集与审计）；MediaMTX 外部鉴权回调；HMAC 签名 S3 证据与算子包下载代理；配置变更广播至 RabbitMQ。 |
| **`aegis-scheduler`** | 主备高可用（Redis 分布式锁选主） | 两阶段全局调度大脑：**阶段 1（算子部署调谐）**按硬件架构/加速器与 `1.15×` 显存账本校验并下发 `DeployOperator`/`UnloadOperator`（支持每节点 `auto_deploy_operators` 开关与 `ref_count > 0` 卸载保护）；**阶段 2（单路摄像头 DAG 管道调度）**确保每路摄像头仅 1 个活跃管道任务（`uq_active_pipeline_cam`），当 `config_version` 变更时下发 `UpsertPipeline` 零中断热更新，维护租约续期与断线故障迁移。 |
| **`aegis-ingest`** | 多实例水平扩展（L4 均衡） | 承接 `aegis-agent` 双向 gRPC 长连接（上报硬件画像、VRAM 账本、已加载算子状态与管道状态，透传 `DeployOperator`/`UnloadOperator`/`UpsertPipeline`/`RemovePipeline`/`RenewLease`）；运行按 `camera_id` 分片锁保护的内存态区域规则引擎（支持 `pipeline_node_id` 支路隔离、常规安全规则与平台侧线性 SOP 状态机）；实时框推 Redis Pub/Sub，报警同步存 S3/PG 并投递 RabbitMQ。 |
| **`aegis-ws`** | 多实例无状态（Nginx 负载均衡） | 浏览器 WebSocket 实时推流网关（JWT 鉴权），订阅 Redis Pub/Sub 按 `camera_id` 隔离推送实时检测框、SOP 实时进度与告警弹窗（慢连接丢旧保新）。 |
| **`aegis-dispatcher`** | 多实例竞争消费（RabbitMQ 均摊） | ① 消费 `alarms.triggered` 经插件化 `Notifier` 推送 Webhook / 企微 / 钉钉 / 声光报警器，借助 DLX 指数退避重试；<br>② 消费 `evidence.record` 异步从 MediaMTX 截取报警前后 MP4 上传 S3 并回填 `alarms.video_object_key`。 |

### 2.2 计算主机侧（每台算力机 1 个纯 Go Agent + 1 个常驻 Unified Operator Runtime）
- **`aegis-agent`**：纯 Go 无 CGO/无视频解码，主动出站 gRPC 连接 `aegis-ingest`；通过 `OperatorCache`（HMAC 签名拉取 + SHA-256 校验 + 路径穿越防卫）管理本机算子缓存；通过 `UnifiedRuntimeClient` 对接本机唯一常驻 Runtime（支持 Runtime 重启自动重放已加载算子与运行中管道）；实时框内存直发、异常事件本地 SQLite/WAL 断网续传。
- **Unified Operator Runtime (`runtime/unified-runtime/`)**：单常驻 Python 进程，提供 `OperatorPool`（`aegis_op_<version_id>` 隔离命名空间、显存监控、原子引用计数）、`StreamPool`（单路一次解码共享帧）、`DAGCompiler`、`PipelineManager`（6 步零中断热更新）与 `LeaseWatchdog`；内置 5 个即用算子包（`person_det`、`vehicle_det`、`helmet_cls`、`smoking_cls`、`person_vehicle_dist`）及 `aegis-op` 打包校验 CLI。

### 2.3 基础设施组件（6 个常驻 + 平台侧按需 `ffmpeg`）
`nginx`、`mediamtx`、`postgres`、`rabbitmq`、`redis`、`minio`（S3 兼容存储，内网默认）。

---

## 3. 专题设计文档索引

| 文档 | 覆盖内容 |
| :--- | :--- |
| [`docs/superpowers/specs/2026-11-29-operator-runtime-dag-design.md`](./docs/superpowers/specs/2026-11-29-operator-runtime-dag-design.md) | 单常驻算子 Runtime + 单摄像头 DAG 管道完整前后端与 Runtime 设计规格 |
| [`docs/superpowers/plans/2026-11-29-operator-runtime-dag-plan.md`](./docs/superpowers/plans/2026-11-29-operator-runtime-dag-plan.md) | 14 任务 TDD 实施计划与审查重点 |
| [`docs/design/01-database-and-storage.md`](./docs/design/01-database-and-storage.md) | PostgreSQL Schema（含 `00003_operator_runtime_dag.sql` 算子与 DAG 管道表）、索引与 S3 存储规范 |
| [`docs/design/02-protocols-and-apis.md`](./docs/design/02-protocols-and-apis.md) | `agent.proto`、`runtime.proto`、算子/管道 REST API、RBAC 矩阵、WS、RabbitMQ、Redis 规范 |
| [`docs/design/03-deployment-and-ops.md`](./docs/design/03-deployment-and-ops.md) | 端口规划、Nginx/MediaMTX 配置、Unified Runtime 常驻部署与离线交付手册 |
| [`docs/design/04-go-coding-standards.md`](./docs/design/04-go-coding-standards.md) | `backend/` 单模块目录结构、包隔离铁律（含 `internal/dagcompiler`）、`log/slog`、`buf` 与 Lint 门禁 |

---

## 集中日志平台与全链路 `trace_id`（2026-12-05 增补）

- **集中日志引擎**：`aegis-infra` 新增内部常驻服务 `victorialogs`（`victoriametrics/victoria-logs`，仅内网 `aegis-net` 可见，**不对外暴露 9428 端口**，通过 `-http.pathPrefix=/ops-logs` 对接 Nginx 反代）；
- **全栈采集器**：平台侧 Swarm `global` 模式运行 `timberio/vector`（采集全部容器 + 宿主机 `aegis-updater` `journald`）；算力节点 `vector-agent` 通过 Nginx `/internal/logs/insert/jsonline`（`X-Agent-Token` 鉴权）回传 `aegis-agent` 与 `aegis-runtime`（统一 JSON 格式）日志；全栈容器开启 `json-file` 轮转（`50m × 5` + gzip 压缩 + `non-blocking`）；
- **Web 控制台与安全鉴权**：前端「平台运维 → 日志中心」（`/system-logs/index`）通过 `POST /api/v1/system/ops-session` 签发 `HttpOnly` 短期签名 Cookie，Nginx `/ops-logs/` 前置 `auth_request` 校验后内嵌原生 `vmui`；同时开放 7 项 VictoriaLogs 运维策略参数（保留天数、磁盘配额、时钟超前容忍、内存占比上限、查询超时、查询并发度、自身日志级别）经 `aegis-updater` 持久化到 `.env` 并秒级滚动生效；
- **全链路 `trace_id`**：Go `slog`（`traceContextHandler`）、HTTP（`X-Trace-Id`）、RabbitMQ（AMQP `Headers["x-trace-id"]`）、gRPC（metadata `x-trace-id`）与 Python `aegis-runtime`（`contextvars`）自动传播 `trace_id`。详细设计见 [`docs/superpowers/specs/2026-12-05-victorialogs-vector-traceid-design.md`](./docs/superpowers/specs/2026-12-05-victorialogs-vector-traceid-design.md)。
