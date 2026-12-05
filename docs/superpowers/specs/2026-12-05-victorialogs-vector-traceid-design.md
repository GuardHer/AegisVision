# AegisVision 集中日志平台（VictoriaLogs + Vector + 全链路 `trace_id`）设计文档

> **日期**：2026-12-05  
> **状态**：待评审  
> **适用范围**：AegisVision 平台多机 Swarm 集群（单机 / HA）、远程算力节点（`aegis-agent` + `aegis-runtime`）、离线安装包与 Web「平台运维」控制台。

---

## 1. 背景与设计目标

当前 AegisVision 7 个 Go 进程已统一输出结构化 JSON 日志，但在多机部署与算力节点扩展后存在以下运维痛点：
1. **查日志需 SSH 上服务器**：只能通过 `aegisctl logs` 或 `aegisctl diag` 逐机排查，无法在 Web 控制台统一检索平台与算力节点日志；
2. **缺少跨服务 `trace_id` 关联**：一次点位配置变更、布防触发或告警产生会穿越 `aegis-api` → `RabbitMQ` → `aegis-scheduler` / `aegis-ingest` → `aegis-agent` → `aegis-runtime` → `aegis-dispatcher`，排障时难以按单条链路串起日志；
3. **Python Runtime 仍为纯文本日志、容器缺少强制轮转**：`aegis-runtime` 输出纯文本不利于字段检索；Docker `json-file` 未统一配置 `max-size` / `max-file` 轮转，长期运行有撑爆磁盘风险。

### 核心目标
1. **零新增对外端口**：`victorialogs`（含内置 `vmui`）与所有其他基座管理后台（RabbitMQ `15672`、MinIO `9001`、PostgreSQL、Redis）一样，**仅运行在 Swarm 内部 `aegis-net` 网络**，严禁对外暴露 `9428` 端口；
2. **原生 `vmui` + 统一 RBAC 鉴权**：通过 Nginx `auth_request` + `aegis-api` 短期签名 Cookie 保护 `/ops-logs/`，仅登录态 `admin` 可访问内置 `vmui`，并无缝嵌入 Web「平台运维 → 日志中心」菜单；
3. **Web 在线管理 VictoriaLogs 运维策略**：开放保留天数、磁盘上限、时钟偏移容忍、内存占比上限、查询超时、查询并发度与自身日志级别共 **7 项安全可控参数**，由 `aegis-updater` 持久化到 `.env` 并秒级滚动生效；
4. **Vector 全栈采集 + 算力节点复用入口回传**：平台侧以 Swarm `global` 模式运行 Vector 采集所有容器与宿主机 `aegis-updater`（`journald`）；算力节点 Vector 复用 Nginx 已有 HTTP 端口（`/internal/logs/insert/jsonline` + `X-Agent-Token`）回传 `aegis-agent` / `aegis-runtime` 日志；
5. **全链路 `trace_id` 透传**：HTTP、RabbitMQ、gRPC（Go ↔ Python）与出站调用全自动注入与传播 `trace_id`，在 `vmui` 中输入一个 `trace_id` 即可还原全链路日志。

---

## 2. 总体架构与数据流

```text
┌─────────────────────────────────────────────────────────────────────────┐
│ 浏览器（仅访问 Nginx 已有 HTTP 端口，如 :8088）                             │
│  ├── /api/v1/system/ops-session       ──► aegis-api 签发 HttpOnly Cookie │
│  ├── /api/v1/system/log-policy        ──► aegis-api ──► aegis-updater    │
│  └── /ops-logs/select/vmui/           ──► Nginx auth_request 校验 Cookie │
│                                           └──► 内网 victorialogs:9428    │
└─────────────────────────────────────────────────────────────────────────┘

┌────────────────────────────┐      ┌────────────────────────────┐
│ 平台节点 VM1 / VM2          │      │ 远程算力节点（CPU / GPU）    │
│  - Go 5 服务 (JSON+trace)  │      │  - aegis-agent (JSON+trace)│
│  - 基础设施容器             │      │  - aegis-runtime(JSON+trace│
│  - 宿主机 aegis-updater     │      │                            │
│  - Vector (Swarm global)   │      │  - Vector (compose)        │
└─────────────┬──────────────┘      └─────────────┬──────────────┘
              │ 内网 aegis-net                     │ HTTPS/HTTP 复用 Nginx :8088
              │ POST victorialogs:9428             │ POST /internal/logs/insert/jsonline
              │      /ops-logs/insert/jsonline     │ Header: X-Agent-Token
              ▼                                    ▼ (Nginx auth_request 校验 Token)
        ┌───────────────────────────────────────────────────┐
        │ VictoriaLogs (aegis-infra_victorialogs, 仅内网)    │
        │  -http.pathPrefix=/ops-logs                       │
        │  卷: aegis_victorialogs_data                      │
        └───────────────────────────────────────────────────┘
```

---

## 3. 安全边界与端口收敛规范

| 服务 | 管理/数据端口 | 是否暴露宿主机 | 访问方式 |
| :--- | :--- | :---: | :--- |
| `postgres` / `redis` | `5432` / `6379` | 否 | 仅 `aegis-net` 内网 |
| `rabbitmq` | `5672` / `15672` | 否 | 仅 `aegis-net` 内网 |
| `minio` | `9000` / `9001` | 否 | 仅 `aegis-net` 内网（证据下载走 `aegis-api` 签名流式代理） |
| **`victorialogs`** | **`9428`** | **否** | **仅 `aegis-net` 内网；浏览器走 Nginx `/ops-logs/` + `admin` Cookie 鉴权；算力节点走 Nginx `/internal/logs/insert/jsonline` + `X-Agent-Token` 鉴权** |
| `nginx` | `${NGINX_HTTP_PORT:-8088}` | 是 | 唯一 Web/API/日志统一入口 |
| `mediamtx` | `8554` / `8189` | 是 | RTSP / WebRTC 媒体流必要端口 |

### 3.1 `vmui` 会话鉴权机制
1. 管理员打开前端「平台运维 → 日志中心」时，前端调用 `POST /api/v1/system/ops-session`（携带现有 Bearer JWT，后端要求 `admin` 角色）；
2. `aegis-api` 使用 `AEGIS_JWT_SECRET` 派生的 HMAC-SHA256 密钥签发 Cookie：
   - Name: `aegis_ops_session`
   - Attributes: `HttpOnly; SameSite=Lax; Path=/ops-logs; Max-Age=7200`（HTTPS 环境自动追加 `Secure`）
   - Payload: `base64url(uid|role|exp_unix).hex(hmac_sha256)`
3. Nginx `location /ops-logs/` 配置 `auth_request /_ops_auth;`，内部子请求 `GET http://aegis-api:8081/internal/ops-auth` 校验 Cookie 签名、`role == "admin"` 与未过期：
   - 合法返回 `204 No Content`，Nginx 放行反代至 `http://victorialogs:9428`（关闭 `proxy_buffering` 以支持 Live Tail 流式输出）；
   - 非法/过期返回 `401 Unauthorized`，严禁匿名访问 `vmui`。

### 3.2 算力节点日志回传鉴权机制
- Nginx 新增 `location = /internal/logs/insert/jsonline`（仅允许 `POST`，`client_max_body_size 16m`），前置 `auth_request /_agent_auth;`；
- `aegis-api` 提供 `GET /internal/agent-auth`（恒定时间比对 `X-Agent-Token` 与 `AEGIS_AGENT_TOKEN`）；
- 校验通过后 Nginx 将请求重写转发至 `http://victorialogs:9428/ops-logs/insert/jsonline`。

---

## 4. VictoriaLogs 可开放到 Web 界面的运维策略参数

VictoriaLogs 原生 `vmui` 为只读查询界面，不支持修改进程参数。我们筛选出 **7 项高运维价值且安全可控** 的参数开放到 Web「日志中心 → 日志策略配置」弹窗中：

| 分组 | API 字段名 | VictoriaLogs CLI Flag | `.env` 变量 | 默认值 | 允许范围 / 校验规则 | 运维用途 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| 存储保留 | `retention_period_days` | `-retentionPeriod` | `VICTORIALOGS_RETENTION_PERIOD` | `30` (`30d`) | 整数 `1` ~ `365` | 日志最长保留天数，超期自动清理 |
| 存储保留 | `max_disk_gb` | `-retention.maxDiskSpaceUsageBytes` | `VICTORIALOGS_MAX_DISK` | `10` (`10GiB`) | 整数 `1` ~ `500` | 日志总磁盘配额上限，超限自动淘汰最旧分区，防撑爆硬盘 |
| 存储保留 | `future_retention_days` | `-futureRetention` | `VICTORIALOGS_FUTURE_RETENTION` | `2` (`2d`) | 整数 `1` ~ `30` | 容忍边缘/算力机时钟超前偏移，避免未校时节点日志被拒收 |
| 资源保护 | `memory_allowed_percent` | `-memory.allowedPercent` | `VICTORIALOGS_MEMORY_PERCENT` | `30` | 整数 `10` ~ `60` | 限制 VictoriaLogs 最大宿主机内存占比，防止挤占核心业务 |
| 查询保护 | `max_query_duration_sec` | `-search.maxQueryDuration` | `VICTORIALOGS_MAX_QUERY_DURATION` | `30` (`30s`) | 整数 `5` ~ `300` | 单次 LogsQL 查询最长耗时，防止全盘慢查询拖垮 CPU |
| 查询保护 | `max_concurrent_queries` | `-search.maxConcurrentRequests` | `VICTORIALOGS_MAX_CONCURRENT_QUERIES` | `4` | 整数 `1` ~ `16` | 同时执行的最大日志查询并发数 |
| 自身日志 | `logger_level` | `-loggerLevel` | `VICTORIALOGS_LOG_LEVEL` | `INFO` | 枚举 `INFO` / `WARN` / `ERROR` | 控制 VictoriaLogs 自身输出日志级别 |

> **刻意不开放的参数**：`-storageDataPath`、`-httpListenAddr`、`-http.pathPrefix`、`-insert.maxLineSizeBytes` 等底层拓扑与路径参数保持固定，避免误配导致服务失联。

### 策略读写链路
- `GET /api/v1/system/log-policy`（仅 `admin`）→ 代理 `aegis-updater` `GET /internal/updater/log-policy`（读取 `.env` 与当前 Swarm 服务生效参数）；
- `PUT /api/v1/system/log-policy`（仅 `admin`，记录审计日志）→ 代理 `aegis-updater` `PUT /internal/updater/log-policy`：
  1. 严格校验 7 项参数白名单与上下界；
  2. 原子写回 `/opt/aegis/deploy/swarm/.env`；
  3. 执行 `docker service update --args ... aegis-infra_victorialogs` 滚动更新（耗时 ~1~2s，Vector 自动缓冲不丢日志，不影响视频流与业务服务）。

---

## 5. 全链路 `trace_id` 设计

### 5.1 统一规范
- **字段名**：全栈所有 JSON 日志统一使用 **`trace_id`**（格式为 UUIDv7 或上游透传的合法 `[A-Za-z0-9._-]{8,64}` 字符串）；
- **向下兼容**：HTTP 层同时支持 `X-Trace-Id` 与 `X-Request-Id`（若仅传 `X-Request-Id` 则复用为 `trace_id`；均未传则生成新 UUIDv7，并在响应头同时回传 `X-Trace-Id` 与 `X-Request-Id`）。

### 5.2 Go 后端自动注入（零入侵核心机制）
1. **`internal/platform/logger/trace.go`**：
   - `WithTraceID(ctx context.Context, traceID string) context.Context`
   - `TraceIDFromContext(ctx context.Context) string`
   - `EnsureTraceID(ctx context.Context) (context.Context, string)`
   - 在 `logger.New` 中使用 `traceContextHandler` 包装底层 `slog.Handler`：在 `Handle(ctx, record)` 中自动检测 `TraceIDFromContext(ctx)`，非空且记录中尚未包含 `trace_id` 时自动附加 `slog.String("trace_id", tid)`；
   - 提供便捷函数 `logger.WithContext(ctx, log)`，方便未传 `ctx` 的局部日志调用也能继承 `trace_id`。
2. **HTTP 入口与出站**：
   - `requestLoggerMiddleware`（`internal/api/router.go`）：提取/生成 `trace_id`，写入 `c.Request = c.Request.WithContext(logger.WithTraceID(c.Request.Context(), tid))`，并在请求日志同时记录 `trace_id`（与 `request_id` 保持一致）；
   - `aegis-api` 调用 `aegis-updater`、`mediamtx` 的出站 HTTP 请求自动透传 `X-Trace-Id`；`aegis-updater` HTTP 中间件提取 `X-Trace-Id` 注入 `r.Context()`。
3. **RabbitMQ 自动透传（`internal/platform/rabbitmq/rabbitmq.go`）**：
   - `publish(ctx, ...)`：若 `TraceIDFromContext(ctx)` 非空，自动写入 `amqp.Publishing.Headers["x-trace-id"]`；
   - `Consume(ctx, ...)`：从 `d.Headers["x-trace-id"]` 还原 `trace_id`（无则生成新 UUIDv7）注入传入 `handler` 的 `ctx`。
   - 效果：`aegis-api` → `aegis-scheduler` / `aegis-ingest` → `aegis-dispatcher` 全部跨队列异步链路自动串联同一个 `trace_id`。
4. **gRPC 自动透传（`aegis-ingest` ↔ `aegis-agent` ↔ `aegis-runtime`）**：
   - Go 侧在 `aegis-agent` 与 `aegis-ingest` 的 gRPC client/server 拦截器中透传 metadata key `x-trace-id`；
   - Python `aegis-runtime` 通过 gRPC `ServerInterceptor` 读取 `x-trace-id` 写入 `contextvars.ContextVar("trace_id")`。

### 5.3 Python Unified Runtime JSON 日志 + `trace_id`
- 新增 `runtime/unified-runtime/aegis_runtime/core/logging_json.py`：
  - `JsonFormatter` 输出与 Go `slog` 对齐的 JSON 行：`{"time":"...","level":"INFO","service":"aegis-runtime","logger":"...","msg":"...","trace_id":"..."}`（`trace_id` 非空时输出，带 `exc_info` 时输出 `err` 字段）；
  - `aegis_runtime/__main__.py` 启用 `JsonFormatter`（可通过 `AEGIS_LOG_FORMAT=text` 回退文本）。

---

## 6. Vector 采集与 Docker 日志轮转配置

### 6.1 Docker `json-file` 日志轮转（全栈强制）
在 `deploy/swarm/stack.app.yml`、`deploy/swarm/stack.infra.yml`、`deploy/agent/docker-compose.yml` 全部服务统一引用：
```yaml
x-logging: &default_logging
  driver: json-file
  options:
    max-size: "50m"
    max-file: "5"
    compress: "true"
    mode: "non-blocking"
    max-buffer-size: "4m"
```

### 6.2 Vector 采集配置
- **平台侧**（`deploy/vector/vector-platform.yaml`，`stack.infra.yml` 中 `mode: global`）：
  - `sources.docker_logs`（采集本机所有 Docker 容器，自动排除 `vector` 自身防递归）；
  - `sources.journald_updater`（采集宿主机 `aegis-updater.service` 日志）；
  - `transforms.parse_logs`（VRL）：解析 Go/Python JSON 载荷，统一标准字段 `_time`、`_msg`、`service`、`level`、`trace_id`、`node_host`、`stack`、`container_name`；
  - `sinks.victorialogs`：HTTP JSON Lines 批量推送到 `http://victorialogs:9428/ops-logs/insert/jsonline?_stream_fields=service,node_host&_msg_field=_msg&_time_field=_time`。
- **算力节点侧**（`deploy/vector/vector-agent.yaml`，`deploy/agent/docker-compose.yml`）：
  - 采集 `aegis-agent`、`aegis-runtime` 容器日志，附加 `node_id=${AEGIS_NODE_ID}`；
  - `sinks.platform_victorialogs`：推送到 `${AEGIS_PLATFORM_LOG_ENDPOINT}`（即 `http://<PLATFORM_IP>:<HTTP_PORT>/internal/logs/insert/jsonline`），请求头带 `X-Agent-Token: ${AEGIS_AGENT_TOKEN}`，开启本地磁盘缓冲（最大 256MB）防断网丢失。

---

## 7. `aegisctl` 与离线安装包适配

1. **`cluster.yaml` & `backend/internal/installer/placement.go`**：
   - `Placement` 结构新增 `VictoriaLogs string` 字段，支持在多机 HA 部署时自由指定 `victorialogs` 调度到 VM1 或 VM2；
   - `GenerateEnv` 新增 7 个 `VICTORIALOGS_*` 默认环境变量，且保留已有 `.env` 值不被覆盖。
2. **离线打包脚本**：
   - `deploy/scripts/pack-infra-offline.sh` 与 `aegisctl init` 将 `victoriametrics/victoria-logs:v1.23.0-victorialogs`（或当前稳定版本）与 `timberio/vector:0.46.1-alpine` 纳入基座镜像列表；
   - `deploy/scripts/pack-agent.sh` 将 `timberio/vector:0.46.1-alpine` 纳入算力节点离线包（仅增 ~35MB）。

---

## 8. 权威文档同步范围

实施完成后需同步更新：
- `DESIGN.md`（补充可观测性与集中日志拓扑）
- `docs/design/02-protocols-and-apis.md`（新增 `/api/v1/system/ops-session`、`/api/v1/system/log-policy`、`/internal/ops-auth`、`/internal/agent-auth` 与 `X-Trace-Id` 规范）
- `docs/design/03-deployment-and-ops.md`（更新基础设施组件列表、Vector 采集说明与 VictoriaLogs 保留策略运维指南）
- `docs/design/04-go-coding-standards.md`（补充 `trace_id` 透传与 `slog` context 日志规范）
