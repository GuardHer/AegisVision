# VictoriaLogs + Vector + 全链路 `trace_id` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a zero-extra-exposed-port centralized logging stack using VictoriaLogs (with auth-protected built-in `vmui`), Vector (platform Swarm `global` + compute-node forwarding), Web-configurable VictoriaLogs operational policies, and end-to-end `trace_id` propagation across Go and Python services.

**Architecture:** `victorialogs` runs strictly inside the Swarm overlay network `aegis-net` with `-http.pathPrefix=/ops-logs`; Nginx protects `/ops-logs/` via `auth_request` backed by `aegis-api` HMAC `HttpOnly` admin session cookies, and protects compute-node Vector ingestion (`/internal/logs/insert/jsonline`) via `X-Agent-Token`. `aegis-updater` persists and applies the 7 whitelisted VictoriaLogs policy parameters to `.env` and `docker service update`. Go `slog` context handler, RabbitMQ AMQP headers, gRPC metadata, and Python `contextvars` propagate `trace_id` end-to-end.

**Tech Stack:** Go 1.26 (`log/slog`, Gin, `amqp091-go`, gRPC), Python 3.11 (`logging`, `contextvars`, `grpc`), VictoriaLogs (`victoriametrics/victoria-logs`), Vector (`timberio/vector`), Nginx 1.27 (`auth_request`), Vue 3 + Element Plus + TypeScript, Docker Swarm.

**Spec:** `docs/superpowers/specs/2026-12-05-victorialogs-vector-traceid-design.md`

## Global Constraints
- Pure Go (`CGO_ENABLED=0`), no `go:embed` frontend, no `AutoMigrate`, zero external public CDN dependencies.
- `victorialogs` (`9428`), `rabbitmq` (`15672`), `minio` (`9001`), `postgres` (`5432`), `redis` (`6379`) MUST NOT publish host ports; only Nginx HTTP port and MediaMTX media ports (`8554`, `8189`) are published.
- All `.sh`, `.yml`, `.yaml`, `.conf` files MUST use LF line endings.
- All new UI copy MUST be kept in sync in `web/locales/zh-CN.yaml` and `web/locales/en.yaml`.
- Every task follows TDD (failing test → verify fail → minimal implementation → verify pass → commit) and passes full verification gates before completion.

## Review Focus
- Expired or tampered `aegis_ops_session` cookie (or non-admin role cookie) sent to `/internal/ops-auth` MUST return `401`, never `200`/`204`.
- Out-of-range or shell-injection values in `PUT /api/v1/system/log-policy` (e.g. `retention_period_days: 0` or `999`, `logger_level: "DEBUG;rm -rf"`) MUST be rejected with `400` before touching `.env` or running `docker service update`.
- Missing or malformed `X-Trace-Id` header (e.g. containing spaces/newlines/control chars) MUST be ignored and replaced with a fresh UUIDv7 to prevent log/header injection.
- `vector` container MUST exclude its own container logs to avoid infinite self-ingestion feedback loops.
- Unauthenticated or wrong-token `POST /internal/logs/insert/jsonline` MUST return `401` before reaching VictoriaLogs.

---

### Task 1: Go `trace_id` Context Propagation (`logger`, HTTP, RabbitMQ, gRPC)

**Files:**
- Create: `backend/internal/platform/logger/trace.go`
- Create: `backend/internal/platform/logger/trace_test.go`
- Modify: `backend/internal/platform/logger/logger.go`
- Modify: `backend/internal/api/router.go:280-306`
- Modify: `backend/internal/platform/rabbitmq/rabbitmq.go:59-78,138-175`
- Modify: `backend/internal/updater/http.go`
- Modify: `backend/internal/api/cluster_ops.go` (outbound `X-Trace-Id` header)
- Modify: `backend/internal/api/upgrade.go` (outbound `X-Trace-Id` header)
- Modify: `backend/internal/agent/` & `backend/internal/ingest/` (gRPC metadata `x-trace-id` propagation)

**Interfaces:**
- Produces:
  - `logger.WithTraceID(ctx context.Context, traceID string) context.Context`
  - `logger.TraceIDFromContext(ctx context.Context) string`
  - `logger.SanitizeTraceID(raw string) string` (accepts `^[A-Za-z0-9._-]{8,64}$`, else `""`)
  - `logger.EnsureTraceID(ctx context.Context) (context.Context, string)`
  - `logger.WithContext(ctx context.Context, base *slog.Logger) *slog.Logger`
  - Automatic `trace_id` injection via `traceContextHandler` inside `logger.New(...)`.

- [ ] **Step 1: Write failing tests in `backend/internal/platform/logger/trace_test.go`**
  - Test `WithTraceID` / `TraceIDFromContext` / `EnsureTraceID` round-trip.
  - Test `SanitizeTraceID` rejects control chars / spaces / too-short strings and accepts valid UUIDv7.
  - Test `logger.New(Options{Service: "aegis-api", Writer: &buf}).InfoContext(ctx, "hello")` emits valid JSON containing `"trace_id":"..."` without duplicating `trace_id` if already explicitly logged.
- [ ] **Step 2: Run `CGO_ENABLED=0 go test ./internal/platform/logger -v` and verify FAIL**
- [ ] **Step 3: Implement `trace.go` and wrap handler in `logger.go`**
- [ ] **Step 4: Wire `trace_id` into HTTP (`router.go`, `updater/http.go`, outbound `X-Trace-Id`), RabbitMQ (`rabbitmq.go` AMQP `Headers["x-trace-id"]`), and gRPC (`x-trace-id` metadata in `agent` / `ingest`) + add unit tests**
- [ ] **Step 5: Run `CGO_ENABLED=0 go test ./internal/platform/logger ./internal/platform/rabbitmq ./internal/api ./internal/updater ./internal/agent ./internal/ingest`**
  - Expected: PASS.
- [ ] **Step 6: Commit**
  - `git commit -m "feat(logging): propagate trace_id across HTTP, RabbitMQ, gRPC and slog context"`

---

### Task 2: Python Unified Runtime JSON Logging + `trace_id` Interceptor

**Files:**
- Create: `runtime/unified-runtime/aegis_runtime/core/logging_json.py`
- Create: `runtime/unified-runtime/tests/test_logging_json.py`
- Modify: `runtime/unified-runtime/aegis_runtime/__main__.py`
- Modify: `runtime/unified-runtime/aegis_runtime/core/server.py` (register gRPC `TraceIDServerInterceptor`)

**Interfaces:**
- Produces:
  - `trace_id_var: contextvars.ContextVar[str]`
  - `JsonLogFormatter(logging.Formatter)` emitting `{"time", "level", "service": "aegis-runtime", "logger", "msg", "trace_id"?}`
  - `configure_logging(fmt: str = "json", level: str = "INFO") -> None`
  - `TraceIDServerInterceptor(grpc.ServerInterceptor)` reading `x-trace-id` metadata into `trace_id_var`.

- [ ] **Step 1: Write failing tests in `runtime/unified-runtime/tests/test_logging_json.py`**
  - Assert `JsonLogFormatter.format(record)` outputs valid JSON with `time`, `level`, `service == "aegis-runtime"`, `logger`, `msg`.
  - Assert setting `trace_id_var` includes `"trace_id"` in formatted JSON and omits it when empty.
  - Assert exception info is serialized into `"err"`.
- [ ] **Step 2: Run `pytest runtime/unified-runtime/tests/test_logging_json.py -v` and verify FAIL**
- [ ] **Step 3: Implement `logging_json.py`, wire `configure_logging` in `__main__.py` and `TraceIDServerInterceptor` in `server.py`**
- [ ] **Step 4: Run `pytest runtime/unified-runtime/tests -v` and verify PASS**
- [ ] **Step 5: Commit**
  - `git commit -m "feat(runtime): switch unified-runtime logs to structured JSON with trace_id"`

---

### Task 3: Ops Session Auth & Agent Log Ingest Auth (`aegis-api` + `nginx.conf`)

**Files:**
- Create: `backend/internal/api/ops_auth.go`
- Create: `backend/internal/api/ops_auth_test.go`
- Modify: `backend/internal/api/router.go` (mount `POST /api/v1/system/ops-session`, `GET /internal/ops-auth`, `GET /internal/agent-auth`)
- Modify: `deploy/nginx/nginx.conf` (add `/_ops_auth`, `/ops-logs/`, `/_agent_auth`, `/internal/logs/insert/jsonline`)

**Interfaces:**
- Produces:
  - `POST /api/v1/system/ops-session` (`admin` JWT required) → sets `HttpOnly; SameSite=Lax; Path=/ops-logs; Max-Age=7200` cookie `aegis_ops_session`, returns `200 { "expires_at": ... }`.
  - `GET /internal/ops-auth` → validates `aegis_ops_session` HMAC + expiry + `role == "admin"`, returns `204` or `401`.
  - `GET /internal/agent-auth` → constant-time compares `X-Agent-Token` with `AEGIS_AGENT_TOKEN`, returns `204` or `401`.

- [ ] **Step 1: Write failing tests in `backend/internal/api/ops_auth_test.go`**
  - Test admin JWT receives signed cookie and `/internal/ops-auth` returns `204`.
  - Test tampered cookie, expired cookie, missing cookie, and non-admin cookie all return `401`.
  - Test `/internal/agent-auth` returns `204` for valid `X-Agent-Token` and `401` for missing/wrong token.
- [ ] **Step 2: Run `CGO_ENABLED=0 go test ./internal/api -run TestOpsAuth -v` and verify FAIL**
- [ ] **Step 3: Implement `ops_auth.go`, mount routes in `router.go`, and add Nginx `auth_request` locations in `deploy/nginx/nginx.conf`**
- [ ] **Step 4: Run `CGO_ENABLED=0 go test ./internal/api -v` and verify PASS**
- [ ] **Step 5: Commit**
  - `git commit -m "feat(auth): add admin ops-session cookie and agent token auth_request endpoints for VictoriaLogs"`

---

### Task 4: VictoriaLogs Operational Policy Management (`aegis-updater` + `aegis-api`)

**Files:**
- Create: `backend/internal/updater/log_policy.go`
- Create: `backend/internal/updater/log_policy_test.go`
- Modify: `backend/internal/updater/http.go` (mount `GET/PUT /internal/updater/log-policy`)
- Modify: `backend/internal/api/cluster_ops.go` (or create `backend/internal/api/log_policy.go` + `log_policy_test.go`)
- Modify: `backend/internal/api/router.go` (mount `GET/PUT /api/v1/system/log-policy` for `admin`)

**Interfaces:**
- Produces:
  - `updater.LogPolicy`:
    ```go
    type LogPolicy struct {
        RetentionPeriodDays  int    `json:"retention_period_days"`  // 1..365, default 30
        MaxDiskGB            int    `json:"max_disk_gb"`            // 1..500, default 10
        FutureRetentionDays  int    `json:"future_retention_days"`  // 1..30, default 2
        MemoryAllowedPercent int    `json:"memory_allowed_percent"` // 10..60, default 30
        MaxQueryDurationSec  int    `json:"max_query_duration_sec"` // 5..300, default 30
        MaxConcurrentQueries int    `json:"max_concurrent_queries"` // 1..16, default 4
        LoggerLevel          string `json:"logger_level"`           // INFO|WARN|ERROR, default INFO
    }
    ```
  - `updater.ValidateLogPolicy(p LogPolicy) error`
  - `(*Service).GetLogPolicy() LogPolicy` & `(*Service).UpdateLogPolicy(ctx context.Context, p LogPolicy) error`
  - `GET /api/v1/system/log-policy` & `PUT /api/v1/system/log-policy` (with audit logging).

- [ ] **Step 1: Write failing tests in `backend/internal/updater/log_policy_test.go`**
  - Test default values when `.env` lacks `VICTORIALOGS_*`.
  - Test validation rejects every out-of-range value (`0`, `366`, `501`, `9`, `61`, `4`, `301`, `17`, `"DEBUG;rm"`).
  - Test `UpdateLogPolicy` persists exact 7 keys to `.env` and passes exact `--args` list to runner without shell interpolation.
- [ ] **Step 2: Run `CGO_ENABLED=0 go test ./internal/updater -run TestLogPolicy -v` and verify FAIL**
- [ ] **Step 3: Implement `log_policy.go`, mount updater endpoints, add `aegis-api` proxy handlers + unit tests**
- [ ] **Step 4: Run `CGO_ENABLED=0 go test ./internal/updater ./internal/api -v` and verify PASS**
- [ ] **Step 5: Commit**
  - `git commit -m "feat(ops): add Web-configurable VictoriaLogs policy API via aegis-updater"`

---

### Task 5: Infrastructure Stack, Vector Configs, Docker Log Rotation & `aegisctl` / Offline Packaging

**Files:**
- Create: `deploy/vector/vector-platform.yaml`
- Create: `deploy/vector/vector-agent.yaml`
- Modify: `deploy/swarm/stack.infra.yml` (add `victorialogs` internal-only service, `vector` global service, `x-logging` rotation on all services)
- Modify: `deploy/swarm/stack.app.yml` (add `x-logging` rotation on all 5 Go services)
- Modify: `deploy/agent/docker-compose.yml` (add `x-logging` rotation + `vector-agent` service)
- Modify: `deploy/cluster.yaml.example` (add `placement.victorialogs`)
- Modify: `backend/internal/installer/config.go`, `placement.go`, `runner.go`, `ops.go`, `config_test.go` (support `placement.victorialogs`, `VICTORIALOGS_*` `.env` defaults, `aegisctl logs` alias `victorialogs`/`vector`, push `victorialogs` & `vector` images to `registry:3`)
- Modify: `deploy/scripts/pack-infra-offline.sh`, `deploy/scripts/pack-agent.sh` (bundle `victoriametrics/victoria-logs` and `timberio/vector`)

**Interfaces:**
- Consumes: `VICTORIALOGS_*` env vars from Task 4, `/internal/logs/insert/jsonline` from Task 3.
- Produces: Ready-to-deploy `stack.infra.yml` + `vector-platform.yaml` + `vector-agent.yaml` + updated offline packagers.

- [ ] **Step 1: Add failing tests in `backend/internal/installer/config_test.go`**
  - Test `ClusterConfig` parses `placement.victorialogs` and generates `stack.infra.override.yml` constraint for `victorialogs`.
  - Test `GenerateEnv` populates all 7 `VICTORIALOGS_*` defaults and preserves existing values.
- [ ] **Step 2: Run `CGO_ENABLED=0 go test ./internal/installer -v` and verify FAIL**
- [ ] **Step 3: Implement `config.go`, `placement.go`, `runner.go`, `ops.go`, Vector YAML configs, Swarm/Agent compose files (all LF), and pack scripts**
- [ ] **Step 4: Run `CGO_ENABLED=0 go test ./...`, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/...`, `bash -n deploy/scripts/*.sh`, and Python YAML syntax validation**
- [ ] **Step 5: Commit**
  - `git commit -m "feat(deploy): add internal VictoriaLogs, Vector collectors, Docker log rotation, and aegisctl placement"`

---

### Task 6: Web Frontend「平台运维 → 日志中心」(`vmui` Embed + Policy Modal)

**Files:**
- Create: `web/src/views/system-logs/index.vue`
- Create: `web/src/views/system-logs/__tests__/systemLogs.spec.ts`
- Modify: `web/src/api/aegis.ts` (add `createOpsSession`, `getLogPolicy`, `updateLogPolicy` + `LogPolicy` type)
- Modify: `web/src/router/modules/aegis.ts` (add `/system-logs/index` under `/platform-ops`)
- Modify: `web/locales/zh-CN.yaml` & `web/locales/en.yaml` (add `menus.aegisSystemLogs` and `aegis.systemLogs.*` keys)

**Interfaces:**
- Consumes: `POST /api/v1/system/ops-session`, `GET/PUT /api/v1/system/log-policy`, `/ops-logs/select/vmui/`.

- [ ] **Step 1: Write failing unit test in `web/src/views/system-logs/__tests__/systemLogs.spec.ts`**
  - Assert mounting the page calls `createOpsSession()` and `getLogPolicy()` before rendering iframe `/ops-logs/select/vmui/`.
  - Assert opening policy dialog displays all 7 fields and submitting calls `updateLogPolicy(payload)`.
- [ ] **Step 2: Run `pnpm --dir web test:unit src/views/system-logs/__tests__/systemLogs.spec.ts` and verify FAIL**
- [ ] **Step 3: Implement API client, `system-logs/index.vue`, router entry, and zh-CN/en i18n keys**
- [ ] **Step 4: Run `pnpm --dir web typecheck && pnpm --dir web test:unit && pnpm --dir web build` and verify PASS**
- [ ] **Step 5: Commit**
  - `git commit -m "feat(web): add Platform Ops Log Center embedding auth-protected VictoriaLogs vmui and policy dialog"`

---

### Task 7: Authoritative Docs Sync & Live 2-VM End-to-End Verification

**Files:**
- Modify: `DESIGN.md`
- Modify: `docs/design/02-protocols-and-apis.md`
- Modify: `docs/design/03-deployment-and-ops.md`
- Modify: `docs/design/04-go-coding-standards.md`

- [ ] **Step 1: Update the 4 authoritative design documents to reflect VictoriaLogs, Vector, `trace_id`, ops-session auth, and `log-policy` API**
- [ ] **Step 2: Commit docs**
  - `git commit -m "docs: document VictoriaLogs, Vector collectors, log policy API, and end-to-end trace_id"`
- [ ] **Step 3: Live 2-VM verification on VM1 (`192.168.0.114`) + VM2 (`192.168.0.124`)**
  - Verify `victorialogs` listens only on `aegis-net` (port `9428` is NOT exposed on host).
  - Verify unauthenticated `GET http://192.168.0.114:8088/ops-logs/select/vmui/` returns `401`.
  - Verify `vector` runs `2/2` (global across VM1 + VM2) and ingests logs from Go services, Nginx, and `aegis-updater`.
  - Verify a live API request's `X-Trace-Id` appears in VictoriaLogs query results across services.
  - Verify `PUT /api/v1/system/log-policy` updates `.env` and rolls `aegis-infra_victorialogs` cleanly.
  - Verify `/system-logs/index` in real browser renders `vmui` and policy dialog with zero console errors.
