# AegisVision Multi-Server High Availability (Option 2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Enable AegisVision to deploy seamlessly across 2–N platform servers + N compute nodes in air-gapped intranets with full application/compute HA, decoupled/externalizable base services, cross-node zero-downtime upgrades via `registry:3`, and a built-in Web Operations page showing real-time server and cluster status — while remaining 100% backward-compatible with single-node deployments.

**Architecture:** Parameterize all middleware/media endpoints and replica counts in `deploy/swarm/stack.app.yml`, layer multi-node HA overrides (`stack.ha.yml` with `registry:3` and node placement constraints, Keepalived VIP), upgrade `upgrade.sh` for multi-replica convergence, internal registry push, and peer web static sync, verify backend HA boundaries (`scheduler` node failover & `evidence` RTSP fallback), and expose host/Swarm cluster telemetry via `aegis-updater` → `aegis-api` → Web UI (`/system-ops/index`).

**Tech Stack:** Pure Go (`CGO_ENABLED=0`, `go test`), Docker Swarm, Keepalived, Docker `registry:3`, Vue 3 + Element Plus + TypeScript + Vitest (`pnpm`), Bash (`set -euo pipefail`, LF line endings).

**Spec:** `docs/superpowers/specs/2026-12-04-multi-server-ha-design.md`

## Global Constraints

- Pure Go (`CGO_ENABLED=0`) — zero CGO, OpenCV, FFmpeg C, or ONNX C bindings.
- Frontend strictly separated from Go binaries (no `go:embed`); all new UI labels synced in `web/locales/zh-CN.yaml` and `web/locales/en.yaml`; all new `ep/*` icons registered in `web/src/components/ReIcon/src/offlineIcon.ts`.
- Air-gapped intranet zero external CDN/runtime dependencies; `registry:3` must be included in `deploy/scripts/pack-infra-offline.sh`.
- All `.sh`, `.yml`, `.conf` files must use LF line endings and pass `bash -n` syntax validation.
- 100% backward-compatible with existing single-node VM deployment and `./deploy/scripts/upgrade.sh` commands.
- PostgreSQL primary-replica replication and MinIO automatic backup/restore are explicitly OUT OF SCOPE for this plan.
- Architecture and ops changes must be synchronized into `docs/design/03-deployment-and-ops.md`.

## Review Focus

1. **`upgrade.sh` multi-replica convergence parsing**: `docker service ls` outputs `2/2`, `0/2`, or `1/3` — parsing must split on `/` and require `running == desired && desired > 0` (and reject empty or non-numeric strings), never hardcode `1/1`.
2. **Single-node backward compatibility when `AEGIS_REGISTRY` is empty and `AEGIS_HA_ENABLED` is unset**: `upgrade.sh` must keep `--resolve-image never`, skip `docker push`, and deploy only `stack.app.yml` without requiring `stack.ha.yml` or SSH keys.
3. **Graceful degradation of `/api/v1/system/cluster-status` when `aegis-updater` is not configured or unreachable**: The API must still return HTTP 200 with `updater_connected: false`, live component health checks, and compute-node summary so the Server Operations UI never crashes in dev or non-updater environments.
4. **Cross-host `aegis-dispatcher` without local `/recordings` volume**: When `RecordingsDir` does not exist on a worker node that does not host MediaMTX, `FFmpegClipGenerator` must cleanly fall back to RTSP recording instead of returning `os.ErrNotExist`.
5. **Cross-platform pure-Go host metrics compilation**: Host metrics collection in `backend/internal/updater` must compile cleanly under `CGO_ENABLED=0` on both Linux (real `/proc` + `syscall.Statfs`) and Windows/macOS (graceful stub) so local Windows `go test ./...` and Linux static builds both pass.

---

### Task 1: Backend HA Boundary Tests & Verification (`scheduler` Failover + `evidence` Cross-Host Fallback)

**Files:**
- Modify: `backend/internal/scheduler/reconciler_test.go`
- Modify: `backend/internal/evidence/recorder_test.go`
- Inspect (modify only if test exposes a gap): `backend/internal/scheduler/reconciler.go`, `backend/internal/evidence/recorder.go`

**Interfaces:**
- Consumes: `scheduler.Reconciler`, `scheduler.Snapshot`, `evidence.FFmpegClipGenerator`, `evidence.ClipInput`
- Produces: Regression tests proving automatic task migration on compute-node timeout and RTSP fallback when local MediaMTX recordings directory is absent on another host.

- [ ] **Step 1: Add compute-node failover test to `backend/internal/scheduler/reconciler_test.go`**

Add `TestReconciler_FailoverMigratesTaskWhenNodeTimesOut`:
- Setup `now := time.Now().UTC()`, `node-a` (last heartbeat `now.Add(-2 * time.Minute)` past `NodeTimeout`, currently running `taskID` for `camID`), and `node-b` (last heartbeat `now`, status `"online"`, `opPerson` already `"ready"`, sufficient VRAM).
- Track `MarkNodeOffline` calls in `memStateStore`.
- Run `rec.ReconcileOnce(ctx)` and assert `node-a` is marked offline, `camID` is reassigned to `node-b`, and `CmdUpsertPipeline` is published for `node-b`.

- [ ] **Step 2: Add cross-host missing `RecordingsDir` fallback test to `backend/internal/evidence/recorder_test.go`**

Add `TestFFmpegClipGenerator_UsesRTSPWhenRecordingsDirMissing`:
- Verify that when `RecordingsDir` points to a non-existent directory, local segment discovery returns empty without fatal error and `FFmpegClipGenerator` uses the RTSP fallback path (`input.StreamURL`).

- [ ] **Step 3: Run Go tests (and fix any real gap if exposed)**

Run: `go test -v ./internal/scheduler ./internal/evidence` (from `backend/`)
Expected: Both new tests PASS.

- [ ] **Step 4: Run full Go test suite & pure-Go build check**

Run: `CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build ./cmd/...` (from `backend/`)
Expected: All packages PASS, all 7 binaries compile cleanly.

- [ ] **Step 5: Commit**

```bash
git add backend/internal/scheduler/ backend/internal/evidence/
git commit -m "test(ha): verify scheduler node failover migration and cross-host recorder RTSP fallback"
```

---

### Task 2: Parameterize Platform Stack & Add Multi-Node HA Overlay (`stack.app.yml`, `stack.ha.yml`, `.env.example`)

**Files:**
- Modify: `deploy/swarm/stack.app.yml`
- Modify: `deploy/swarm/.env.example`
- Create: `deploy/swarm/stack.ha.yml`

**Interfaces:**
- Produces env vars consumed by `stack.app.yml`, `stack.ha.yml`, and `upgrade.sh`:
  - `POSTGRES_HOST` (default `postgres`), `POSTGRES_PORT` (default `5432`)
  - `REDIS_HOST` (default `redis`), `REDIS_PORT` (default `6379`)
  - `RABBITMQ_HOST` (default `rabbitmq`), `RABBITMQ_PORT` (default `5672`)
  - `S3_ENDPOINT` (default `http://minio:9000`)
  - `MEDIAMTX_API_URL` (default `http://mediamtx:9997`), `MEDIAMTX_INTERNAL_RTSP_URL` (default `rtsp://mediamtx:8554`)
  - `AEGIS_API_REPLICAS`, `AEGIS_SCHEDULER_REPLICAS`, `AEGIS_INGEST_REPLICAS`, `AEGIS_WS_REPLICAS`, `AEGIS_DISPATCHER_REPLICAS` (default `1` in `stack.app.yml`, overridden to `2` in `stack.ha.yml`)
  - `AEGIS_HA_ENABLED` (default `false`), `AEGIS_WEB_SYNC_HOSTS` (default empty), `AEGIS_REGISTRY_PORT` (default `5000`)

- [ ] **Step 1: Parameterize middleware/media endpoints & replica counts in `deploy/swarm/stack.app.yml`**

- Replace hardcoded `@postgres:5432`, `redis:6379`, `@rabbitmq:5672/`, `http://minio:9000`, `http://mediamtx:9997`, `rtsp://mediamtx:8554` with parameterized defaults.
- Allow per-service replica override via `${AEGIS_*_REPLICAS:-1}` while preserving `order: start-first`, `failure_action: rollback`, and single-node compatibility.

- [ ] **Step 2: Create `deploy/swarm/stack.ha.yml` (Swarm HA Overlay with `registry:3`)**

- Override all 5 Go services with `${AEGIS_*_REPLICAS:-2}` and `placement.preferences: [{ spread: node.id }]` so replicas spread across 2–N platform hosts.
- Add internal offline registry service `registry` using **`image: registry:3`**, published port `${AEGIS_REGISTRY_PORT:-5000}:5000`, persistent volume `aegis_registry_data:/var/lib/registry`, and `placement.constraints: [node.role == manager]`.
- Include documented comments for optional base-service node label placement (`aegis_db == primary`, `aegis_media == true`, `aegis_edge == true`).

- [ ] **Step 3: Update `deploy/swarm/.env.example`**

- Document HA variables (`AEGIS_HA_ENABLED`, `AEGIS_REGISTRY`, `AEGIS_WEB_SYNC_HOSTS`, `AEGIS_*_REPLICAS`, `AEGIS_PEER_UPDATER_URLS`) and external/split middleware overrides (`POSTGRES_HOST`, `REDIS_HOST`, `RABBITMQ_HOST`, `S3_ENDPOINT`, `MEDIAMTX_API_URL`, `MEDIAMTX_INTERNAL_RTSP_URL`).

- [ ] **Step 4: Validate YAML syntax and LF endings**

Run: Python `yaml.safe_load` check on `deploy/swarm/stack.app.yml` and `deploy/swarm/stack.ha.yml` + LF check.
Expected: Zero errors, LF endings only.

- [ ] **Step 5: Commit**

```bash
git add deploy/swarm/stack.app.yml deploy/swarm/stack.ha.yml deploy/swarm/.env.example
git commit -m "feat(deploy): parameterize middleware endpoints and add multi-node Swarm HA overlay with registry:3"
```

---

### Task 3: Keepalived VIP Templates & Offline `registry:3` Packaging

**Files:**
- Create: `deploy/ha/keepalived/keepalived-master.conf.example`
- Create: `deploy/ha/keepalived/keepalived-backup.conf.example`
- Create: `deploy/ha/keepalived/check_aegis_edge.sh`
- Modify: `deploy/scripts/pack-infra-offline.sh`

**Interfaces:**
- Produces:
  - `deploy/ha/keepalived/check_aegis_edge.sh` (exit 0 when local Nginx HTTP and Docker daemon healthy; exit 1 triggers VIP failover within 3s)
  - `registry:3` included in `aegisvision-infra-offline.tar.gz` manifest and exported image tarball

- [ ] **Step 1: Create `deploy/ha/keepalived/check_aegis_edge.sh`**

- Probe local Nginx HTTP endpoint (`curl -sf --max-time 2 http://127.0.0.1:${NGINX_HTTP_PORT:-80}/`) and Docker daemon responsiveness; exit non-zero on failure.

- [ ] **Step 2: Create `keepalived-master.conf.example` and `keepalived-backup.conf.example`**

- Configure unicast VRRP (`unicast_src_ip` / `unicast_peer`), `vrrp_script chk_aegis_edge` (`interval 2`, `fall 2`, `rise 2`, `weight -30`), and priority templates supporting 2–N edge nodes (`110`, `100`, `90`, ...).

- [ ] **Step 3: Add `registry:3` to `deploy/scripts/pack-infra-offline.sh`**

- Append `"registry:3"` to `INFRA_IMAGES` and `manifest.json` image list, preserving `DOCKER_REGISTRY_MIRROR` pre-pull + fallback behavior.

- [ ] **Step 4: Validate script syntax and LF endings**

Run: `bash -n deploy/ha/keepalived/check_aegis_edge.sh && bash -n deploy/scripts/pack-infra-offline.sh` + LF check.
Expected: Exit 0, zero syntax errors.

- [ ] **Step 5: Commit**

```bash
git add deploy/ha/keepalived/ deploy/scripts/pack-infra-offline.sh
git commit -m "feat(ha): add Keepalived VIP templates and include registry:3 in infra offline bundle"
```

---

### Task 4: Multi-Node Zero-Downtime Upgrade & Rollback (`deploy/scripts/upgrade.sh`)

**Files:**
- Modify: `deploy/scripts/upgrade.sh`

**Interfaces:**
- Consumes env vars from Task 2: `AEGIS_HA_ENABLED`, `AEGIS_REGISTRY`, `AEGIS_WEB_SYNC_HOSTS`, `AEGIS_WEB_SYNC_USER`, `POSTGRES_HOST`, `POSTGRES_PORT`
- Produces: Multi-replica-safe `wait_stack_converged`, internal registry push helper `push_images_to_registry`, remote web atomic sync helper `sync_web_to_peers`, and transparent single/multi-node `cmd_upgrade` & `cmd_rollback`.

- [ ] **Step 1: Fix `wait_stack_converged` for arbitrary replica counts (`N/M`)**

- Split `replicas` into `running` and `desired`; converge only when `state != "updating"` and both are numeric with `desired > 0 && running == desired`.

- [ ] **Step 2: Support `POSTGRES_HOST:POSTGRES_PORT` in `run_db_migrate` and `backup_postgres`**

- Use `${POSTGRES_HOST:-postgres}:${POSTGRES_PORT:-5432}` in `run_db_migrate`; in `backup_postgres`, use local `${INFRA_STACK}_postgres` container if present, otherwise skip cleanly with an informative log if PG is external.

- [ ] **Step 3: Add `push_images_to_registry` and `deploy_app_stack` helpers**

- Normalize trailing `/` on `AEGIS_REGISTRY`.
- When `AEGIS_REGISTRY` is set: tag & push all 5 `aegisvision/<svc>:<ver>` images to `${AEGIS_REGISTRY}aegisvision/<svc>:<ver>`, and omit `--resolve-image never` so all Swarm nodes pull from `registry:3`.
- When `AEGIS_HA_ENABLED=true`: deploy with `-c "${SWARM_DIR}/stack.app.yml" -c "${SWARM_DIR}/stack.ha.yml"`.
- Preserve exact single-node behavior when `AEGIS_REGISTRY` is empty and `AEGIS_HA_ENABLED` is false/unset.

- [ ] **Step 4: Add `sync_web_to_peers` for multi-host Nginx static synchronization**

- When `AEGIS_WEB_SYNC_HOSTS` is non-empty: stream `web-dist.tar.gz` over SSH to each peer host, preserve previous `static/` chunks, and atomically swap `${AEGIS_WEB_ROOT}/current`.
- On `cmd_rollback`: atomically revert `${AEGIS_WEB_ROOT}/current` on each peer host as well.

- [ ] **Step 5: Validate `upgrade.sh` syntax and replica-parsing logic**

Run: `bash -n deploy/scripts/upgrade.sh` + LF check + test `N/M` parser on `1/1`, `2/2`, `1/2`, `0/2`, `""`.
Expected: Exit 0, all cases pass.

- [ ] **Step 6: Commit**

```bash
git add deploy/scripts/upgrade.sh
git commit -m "feat(deploy): support multi-node Swarm upgrades, registry:3 push, and peer web sync"
```

---

### Task 5: Server & Cluster Operations Monitoring (Backend + Frontend `/system-ops/index`)

**Files:**
- Create: `backend/internal/updater/cluster.go`
- Create: `backend/internal/updater/host_metrics_linux.go`
- Create: `backend/internal/updater/host_metrics_other.go`
- Create: `backend/internal/updater/cluster_test.go`
- Modify: `backend/internal/updater/http.go`
- Modify: `backend/internal/updater/service.go` (add `PeerUpdaterURLs` config field)
- Modify: `backend/cmd/aegis-updater/main.go` (read `AEGIS_PEER_UPDATER_URLS`)
- Create: `backend/internal/api/cluster_ops.go`
- Create: `backend/internal/api/cluster_ops_test.go`
- Modify: `backend/internal/api/router.go` (wire `GET /api/v1/system/cluster-status` under `adminOnly`)
- Modify: `web/src/api/aegis.ts` (add `ClusterStatusPayload` types & `getClusterStatus()`)
- Create: `web/src/views/system-ops/index.vue`
- Modify: `web/src/router/modules/aegis.ts` (add `/system-ops/index` under `/system`)
- Modify: `web/src/components/ReIcon/src/offlineIcon.ts` (register icon if new, e.g. `ep/data-analysis` or `ep/platform`)
- Modify: `web/locales/zh-CN.yaml` & `web/locales/en.yaml`

**Interfaces:**
- Produces:
  - `aegis-updater`: `GET /internal/updater/cluster-status` returning JSON `{ collected_at, host, swarm_nodes, swarm_services }`
  - `aegis-api`: `GET /api/v1/system/cluster-status` (`adminOnly`) returning `{ collected_at, updater_connected, updater_error?, host?, swarm_nodes, swarm_services, components, compute_summary, compute_nodes }`
  - Frontend route: `/system-ops/index` (`AegisSystemOps`, `roles: ["admin"]`)

- [ ] **Step 1: Write failing unit tests for `updater.ParseSwarmNodes` / `ParseSwarmServices` and `api` cluster-status handler**

- In `backend/internal/updater/cluster_test.go`: test parsing `docker node ls`/`inspect` JSON and `docker service ls` JSON (`2/2` healthy vs `1/2` degraded), plus host metrics struct serialization.
- In `backend/internal/api/cluster_ops_test.go`: test `GET /api/v1/system/cluster-status` both when mock `aegis-updater` returns cluster telemetry and when `AEGIS_UPDATER_URL` is unset (graceful degradation, HTTP 200 with `updater_connected: false`).

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/updater ./internal/api -run "TestCluster|TestParseSwarm"` (from `backend/`)
Expected: FAIL (symbols not yet defined).

- [ ] **Step 3: Implement `updater` cluster telemetry & cross-platform host metrics**

- Implement pure-Go Linux `/proc/stat`, `/proc/meminfo`, `/proc/uptime`, `/proc/loadavg`, `syscall.Statfs("/")` in `host_metrics_linux.go` and graceful non-Linux fallback in `host_metrics_other.go`.
- Implement `CollectClusterStatus(ctx)` in `cluster.go` executing `docker node ls`, `docker node inspect`, `docker service ls`, and optional peer `AEGIS_PEER_UPDATER_URLS` merge; expose via `GET /internal/updater/cluster-status` in `http.go`.

- [ ] **Step 4: Implement `GET /api/v1/system/cluster-status` in `backend/internal/api/cluster_ops.go` and wire router**

- Proxy `/internal/updater/cluster-status` when configured (never failing the whole endpoint if updater is unreachable), combine with existing component health probes (PG/Redis/RabbitMQ/MinIO/MediaMTX) and `ListAgentNodes` compute summary.

- [ ] **Step 5: Run Go tests & build**

Run: `CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build ./cmd/...` (from `backend/`)
Expected: All tests PASS, all 7 binaries compile cleanly.

- [ ] **Step 6: Implement Frontend `/system-ops/index` page, route, offline icon, and i18n**

- Add TypeScript types and `getClusterStatus()` in `web/src/api/aegis.ts`.
- Create `web/src/views/system-ops/index.vue`:
  - Top bar with manual refresh + 10s auto-refresh toggle + last-updated timestamp;
  - 4 KPI cards (Platform Servers, Service Replicas, Base Components, Compute Nodes);
  - Platform Servers table (Hostname/IP, Swarm Role & Leader badge, Ready/Down status, Node Labels, CPU/Memory/Disk progress bars, Uptime);
  - Swarm Services table grouped by App (`aegis-app`) & Infra (`aegis-infra`) with replica health badges (`2/2`, `1/2`, `0/2`);
  - Base Component Health + Compute Nodes quick overview (with link to `/nodes/index`).
- Register route in `web/src/router/modules/aegis.ts`, icon in `offlineIcon.ts`, and complete Chinese/English labels in `web/locales/zh-CN.yaml` & `web/locales/en.yaml`.

- [ ] **Step 7: Run Frontend verification gates**

Run: `pnpm.cmd --dir web typecheck && pnpm.cmd --dir web test:unit && pnpm.cmd --dir web build`
Expected: All 3 gates PASS with zero errors.

- [ ] **Step 8: Commit**

```bash
git add backend/internal/updater/ backend/cmd/aegis-updater/ backend/internal/api/ web/
git commit -m "feat(ops): add server & cluster status monitoring API and Web Operations page"
```

---

### Task 6: Update Multi-Server HA Deployment & Failover Runbook

**Files:**
- Modify: `docs/design/03-deployment-and-ops.md`

**Interfaces:**
- Documents all artifacts produced in Tasks 1–5 with exact filenames, env vars, ports, and operational commands.

- [ ] **Step 1: Update `docs/design/03-deployment-and-ops.md`**

Add/update the **Multi-Server High Availability Deployment (2–N Platform Nodes + N Compute Nodes)** chapter covering:
1. Supported topologies (Single-node / External HA Infra + 2–N App Nodes / Self-hosted 2–N Platform Nodes + N Compute Nodes) and Swarm Manager odd-count rule (1 / 3 / 5);
2. Free allocation of base services via Swarm node labels (`aegis_db`, `aegis_media`, `aegis_registry`, `aegis_edge`) and recommended 2-node balanced placement;
3. Firewall port matrix (HTTP `80/443`, Ingest gRPC `9090`, MediaMTX RTSP `8554` / WebRTC `8189`, Swarm `2377/tcp`, `7946/tcp+udp`, `4789/udp`, VRRP protocol `112`, Registry `5000`, Updater `18090`);
4. Step-by-step air-gapped cluster bootstrap, Keepalived setup, `registry:3` multi-node zero-downtime upgrade/rollback, and `AEGIS_PEER_UPDATER_URLS` setup for multi-host server monitoring in `/system-ops/index`;
5. Fault-injection & failover drill checklist (kill GPU node, kill Go container, stop primary Nginx).

- [ ] **Step 2: Cross-check all referenced paths, env vars, and flags against Tasks 2–5**

Verify every filename, env var, and command in `docs/design/03-deployment-and-ops.md` matches the actual implementation.

- [ ] **Step 3: Commit**

```bash
git add docs/design/03-deployment-and-ops.md
git commit -m "docs(ops): document multi-server HA deployment, registry:3 upgrades, and server ops monitoring"
```
