# AegisVision Offline First-Time Installer & `aegisctl` CLI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Deliver production-grade offline first-time software installers (Platform Full Installer + All-in-One Compute-Node Installer) powered by a zero-dependency pure-Go CLI (`aegisctl`) with flexible multi-node base-infra placement and optimized Jenkins packaging.

**Architecture:** Build `backend/internal/installer` + `backend/cmd/aegisctl` (pure Go, `CGO_ENABLED=0`) to orchestrate preflight checks, `.env` secret generation, `cluster.yaml` parsing, dynamic `stack.infra.override.yml` placement generation, Swarm/Registry bootstrap, peer `join`, and `agent-install`; update `stack.infra.yml` for `${AEGIS_INFRA_REGISTRY:-}` prefixing; add `deploy/scripts/pack-installer.sh`, enhance `pack-upgrade.sh` & `pack-agent.sh`, and wire `PACK_INSTALLER` into `Jenkinsfile` with build-artifact reuse.

**Tech Stack:** Pure Go (`CGO_ENABLED=0`, `go test`, `gopkg.in/yaml.v3`), Docker Swarm, Docker `registry:3`, Bash (`set -euo pipefail`, LF line endings), Jenkins Declarative Pipeline.

**Spec:** `docs/superpowers/specs/2026-12-04-offline-installer-and-aegisctl-design.md`

## Global Constraints

- Pure Go (`CGO_ENABLED=0`) — zero CGO; `backend/internal/installer` and `backend/cmd/aegisctl` MUST NOT import any of the 6 platform service packages (`api`, `scheduler`, `ingest`, `ws`, `notifier`/`evidence`, `agent`).
- Zero external runtime dependencies on customer Linux hosts beyond pre-installed Docker Engine (no `git`, `go`, `node`, `jq`, or `python3` required).
- All `.sh` and `.yml` files must use LF line endings and pass `bash -n` / YAML validation.
- 100% backward-compatible with existing `upgrade.sh`, `upgrade-agent.sh`, and Web UI platform/compute-node upgrade upload flows.
- Git-host agnostic: never hardcode GitHub URLs in scripts, `Jenkinsfile`, or docs.
- Update `docs/design/03-deployment-and-ops.md` to document `aegisctl` and the offline first-time installers.

## Review Focus

1. **`daemon.json` safe JSON merge during `aegisctl join` / `init`**: Must preserve existing keys (such as `registry-mirrors`, `log-driver`, `data-root`) when adding `insecure-registries`, and handle missing or empty `/etc/docker/daemon.json` without corrupting Docker startup.
2. **Single-node vs HA `stack.infra.yml` image prefixing**: When `AEGIS_INFRA_REGISTRY` is empty (single-node), image names must remain bare (`postgres:16-alpine`); when set (`192.168.0.114:5000/`), all 6 infra services must resolve from the internal `registry:3` without double slashes.
3. **Backward compatibility of `aegisvision-agent-<ver>-<cpu|gpu>.tar.gz` with `upgrade-agent.sh`**: Adding `install-agent.sh`, `bin/`, and `deploy/` inside the agent tarball must NOT break `upgrade-agent.sh` (which extracts `manifest.json` and `agent-images.tar.gz` from the archive root).
4. **Idempotent `.env` generation in `aegisctl init`**: Re-running `aegisctl init` on a host with an existing `.env` must preserve existing secrets/passwords unless `--force-regenerate-secrets` is passed, preventing accidental Postgres/MinIO credential lockout.
5. **Jenkins `PACK_INSTALLER` artifact reuse**: When `PACK_INSTALLER=true` is run together with `PACK_UPGRADE=true` or `PACK_INFRA=true`, `pack-installer.sh` must reuse existing archives via `--infra-bundle` / `--upgrade-bundle` instead of rebuilding 5 Go images and frontend twice.

---

### Task 1: Pure-Go `installer` Core Package (Config, Secret Gen, Placement Overlay, `daemon.json` Merge)

**Files:**
- Create: `backend/internal/installer/config.go`
- Create: `backend/internal/installer/placement.go`
- Create: `backend/internal/installer/docker_daemon.go`
- Create: `backend/internal/installer/config_test.go`

**Interfaces:**
- Produces:
  - `installer.ClusterConfig` struct (YAML-mapped: `Mode`, `AdvertiseIP`, `HTTPPort`, `RegistryPort`, `InstallDir`, `PeerUpdaters`, `Infra.Placement`)
  - `installer.LoadClusterConfig(path string) (ClusterConfig, error)`
  - `installer.GenerateEnv(cfg ClusterConfig, existing map[string]string) (map[string]string, error)`
  - `installer.RenderEnvFile(kv map[string]string) string`
  - `installer.RenderInfraOverrideYAML(placement map[string]string) (string, error)`
  - `installer.MergeInsecureRegistry(existingJSON []byte, registryAddr string) ([]byte, error)`

- [ ] **Step 1: Write failing unit tests in `backend/internal/installer/config_test.go`**

Test cases:
- `TestGenerateEnv_PreservesExistingSecretsAndFillsMissing`: verifies fresh run generates non-empty random passwords/tokens (`POSTGRES_PASSWORD`, `REDIS_PASSWORD`, `RABBITMQ_PASSWORD`, `MINIO_ROOT_PASSWORD`, `AEGIS_JWT_SECRET`, `AEGIS_EVIDENCE_SIGN_SECRET`, `AEGIS_AGENT_TOKEN`, `AEGIS_UPDATER_TOKEN`), and re-run with existing map preserves them.
- `TestRenderInfraOverrideYAML_SplitPlacement`: verifies `postgres/redis/rabbitmq` on `node.role==manager` and `minio/mediamtx` on `node.hostname==ubuntu-server` renders valid Swarm compose overlay YAML with `deploy.placement.constraints`.
- `TestMergeInsecureRegistry_PreservesExistingKeysAndDeduplicates`: verifies empty input, valid JSON with `registry-mirrors`, and duplicate registry entry handling.
- `TestLoadClusterConfig_ValidatesModeAndDefaults`: verifies defaults (`http_port=8088`, `registry_port=5000`, `install_dir=/opt/aegis`) and rejects invalid `mode`.

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/installer/...` (from `backend/`)
Expected: FAIL (package/symbols do not exist yet).

- [ ] **Step 3: Implement `config.go`, `placement.go`, and `docker_daemon.go`**

Implement pure-Go `crypto/rand` secret generator, `ClusterConfig` YAML loader/validator, deterministic `.env` renderer, `stack.infra.override.yml` generator, and lossless JSON map merger for `/etc/docker/daemon.json`.

- [ ] **Step 4: Run tests to verify pass**

Run: `CGO_ENABLED=0 go test -v ./internal/installer/...` (from `backend/`)
Expected: All unit tests PASS.

- [ ] **Step 5: Commit**

```bash
git add backend/internal/installer/
git commit -m "feat(installer): add ClusterConfig, idempotent env generator, infra placement overlay, and daemon.json merger"
```

---

### Task 2: `aegisctl` CLI Entrypoint & Execution Engine (`init`, `deploy`, `join`, `agent-install`, `status`, `upgrade`, `rollback`, `uninstall`)

**Files:**
- Create: `backend/internal/installer/runner.go` (command runner interface + preflight checks + Swarm/Registry/Updater orchestration)
- Create: `backend/internal/installer/runner_test.go`
- Create: `backend/cmd/aegisctl/main.go`

**Interfaces:**
- Consumes: `installer.ClusterConfig`, `installer.GenerateEnv`, `installer.RenderInfraOverrideYAML`, `installer.MergeInsecureRegistry`
- Produces:
  - `backend/cmd/aegisctl` static binary supporting:
    - `aegisctl init [--mode single|ha-primary] [--config cluster.yaml] [--advertise-ip IP] [--http-port 8088] [--defer-stacks] [--non-interactive] [--bundle-dir DIR]`
    - `aegisctl deploy [--config /opt/aegis/deploy/cluster.yaml]`
    - `aegisctl join --manager-ip IP --join-token TOKEN --updater-token TOKEN [--registry-port 5000] [--bundle-dir DIR]`
    - `aegisctl agent-install --platform-ip IP --agent-token TOKEN [--node-id ID] [--variant cpu|gpu] [--bundle-dir DIR]`
    - `aegisctl status`
    - `aegisctl upgrade <bundle.tar.gz>` / `aegisctl rollback`
    - `aegisctl uninstall [--yes] [--purge-data]`
    - `aegisctl -version`

- [ ] **Step 1: Write failing unit tests in `backend/internal/installer/runner_test.go`**

Test with a mock `CmdRunner` (no real Docker calls in unit tests):
- `TestPreflight_DetectsMissingDockerOrPortConflict`
- `TestInitSingle_OrchestratesSwarmInfraUpdaterAndUpgrade`: asserts ordered execution of `docker swarm init`, `docker network create`, `docker load`, `docker stack deploy`, systemd `aegis-updater` install, and `upgrade.sh`.
- `TestInitHAPrimaryDeferStacks_BootstrapsRegistryAndPushesInfraImages`: asserts `--defer-stacks` starts `registry:3`, tags & pushes all 8 infra images to `<ip>:5000/`, and prints the exact `aegisctl join` command without deploying `aegis-infra` yet.
- `TestJoinWorker_MergesDaemonJSONAndJoinsSwarm`

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/installer/...` (from `backend/`)
Expected: FAIL.

- [ ] **Step 3: Implement `runner.go` and `backend/cmd/aegisctl/main.go`**

Wire clean subcommand dispatch using Go standard `flag` package (zero extra CLI framework bloat), interactive prompts when `--non-interactive` is not set, systemd `aegis-updater.service` installation from prebuilt `bin/aegis-updater` (no Go compiler needed on target host!), and clear Chinese/English operator summary output.

- [ ] **Step 4: Run Go tests & cross-compile check**

Run: `CGO_ENABLED=0 go test ./... && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/...` (from `backend/`)
Expected: All tests PASS and all 8 binaries (including `aegisctl`) compile cleanly.

- [ ] **Step 5: Commit**

```bash
git add backend/internal/installer/ backend/cmd/aegisctl/
git commit -m "feat(aegisctl): implement pure-Go offline installer & cluster management CLI"
```

---

### Task 3: Parameterize `stack.infra.yml` Registry Prefix & Add `cluster.yaml.example` / `install-updater.sh` Prebuilt Binary Support

**Files:**
- Modify: `deploy/swarm/stack.infra.yml`
- Modify: `deploy/scripts/install-updater.sh` (prefer prebuilt binary via `AEGIS_UPDATER_BIN` if present, fallback to `go build` only in dev repo)
- Create: `deploy/cluster.yaml.example`

**Interfaces:**
- Produces:
  - `${AEGIS_INFRA_REGISTRY:-}` prefix on all 6 service images in `deploy/swarm/stack.infra.yml`
  - `deploy/cluster.yaml.example` documented template for single-node and 2-node split-infra HA

- [ ] **Step 1: Add `${AEGIS_INFRA_REGISTRY:-}` prefix to all 6 images in `deploy/swarm/stack.infra.yml`**

Keep default empty (`${AEGIS_INFRA_REGISTRY:-}postgres:16-alpine`, etc.) so single-node deployments remain 100% identical.

- [ ] **Step 2: Update `deploy/scripts/install-updater.sh` to support prebuilt binary**

If `AEGIS_UPDATER_BIN` (or `${REPO_ROOT}/bin/aegis-updater`) exists, install it directly without invoking `go` or `docker run golang:1.26-alpine`.

- [ ] **Step 3: Create `deploy/cluster.yaml.example`**

Include clear commented examples for single-node and 2-node split infra (`postgres/redis/rabbitmq` on VM1, `minio/mediamtx` on VM2).

- [ ] **Step 4: Validate YAML syntax, `bash -n`, and LF line endings**

Run: Python `yaml.safe_load` on `deploy/swarm/stack.infra.yml` & `deploy/cluster.yaml.example` + `bash -n deploy/scripts/install-updater.sh` + LF check.
Expected: Exit 0, zero errors.

- [ ] **Step 5: Commit**

```bash
git add deploy/swarm/stack.infra.yml deploy/scripts/install-updater.sh deploy/cluster.yaml.example
git commit -m "feat(deploy): support internal registry prefix in stack.infra.yml and prebuilt updater binary"
```

---

### Task 4: Offline Installer Packaging Scripts (`pack-installer.sh`, Enhanced `pack-agent.sh` & `pack-upgrade.sh`)

**Files:**
- Create: `deploy/scripts/pack-installer.sh`
- Modify: `deploy/scripts/pack-agent.sh`
- Modify: `deploy/scripts/pack-upgrade.sh`

**Interfaces:**
- Produces:
  - `deploy/scripts/pack-installer.sh [--version VER] [--out-dir DIR] [--infra-bundle PATH] [--upgrade-bundle PATH]` -> outputs `aegisvision-<VER>-platform-installer-linux-amd64.tar.gz` containing `install.sh`, `uninstall.sh`, `README-INSTALL.md`, `manifest.json`, `bin/{aegisctl,aegis-updater}`, `deploy/`, and `bundles/{infra-images.tar.gz,aegisvision-<VER>-upgrade.tar.gz}`.
  - Enhanced `pack-agent.sh` -> embeds `install-agent.sh`, `bin/{aegisctl,aegis-updater}`, `deploy/agent/{docker-compose.yml,agent.yaml.example}`, `deploy/scripts/upgrade-agent.sh` alongside existing root `manifest.json` & `agent-images.tar.gz`.
  - Enhanced `pack-upgrade.sh` -> embeds prebuilt `bin/aegis-updater` and `deploy/swarm/*.yml` optionally inside the upgrade bundle while preserving 100% compatibility with existing `upgrade.sh`.

- [ ] **Step 1: Create `deploy/scripts/pack-installer.sh`**

Cross-compile static Linux amd64 `aegisctl` & `aegis-updater` (via local `go` or `golang:1.26-alpine` container), reuse `--infra-bundle` / `--upgrade-bundle` if supplied (else invoke `pack-infra-offline.sh` / `pack-upgrade.sh`), assemble thin `install.sh` & `uninstall.sh`, `README-INSTALL.md`, `deploy/` runtime files (no source code!), and `manifest.json` with SHA256 checksums.

- [ ] **Step 2: Enhance `deploy/scripts/pack-agent.sh`**

Build static Linux amd64 `aegisctl` & `aegis-updater` and include `install-agent.sh`, `bin/`, `deploy/agent/docker-compose.yml`, `deploy/agent/agent.yaml.example`, and `deploy/scripts/upgrade-agent.sh` inside `aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz` while keeping `manifest.json` and `agent-images.tar.gz` at archive root.

- [ ] **Step 3: Enhance `deploy/scripts/pack-upgrade.sh`**

Include `bin/aegis-updater` and `deploy/swarm/*.yml` in `aegisvision-<VERSION>-upgrade.tar.gz` (non-breaking additive files).

- [ ] **Step 4: Validate all packaging scripts**

Run: `bash -n deploy/scripts/pack-installer.sh deploy/scripts/pack-agent.sh deploy/scripts/pack-upgrade.sh` + LF line-ending check.
Expected: Exit 0, zero syntax errors, LF only.

- [ ] **Step 5: Commit**

```bash
git add deploy/scripts/pack-installer.sh deploy/scripts/pack-agent.sh deploy/scripts/pack-upgrade.sh
git commit -m "feat(packaging): add full offline platform installer script and all-in-one compute-node bundle"
```

---

### Task 5: Optimize `Jenkinsfile` & Update Operations Runbook

**Files:**
- Modify: `Jenkinsfile`
- Modify: `docs/design/03-deployment-and-ops.md`

**Interfaces:**
- Produces:
  - Jenkins parameter `PACK_INSTALLER` (boolean, default `false`) and stage `Pack Air-Gapped Platform Installer` reusing `dist-infra/` & `dist-upgrade/` artifacts when built in the same run, archiving `dist-installer/aegisvision-*-platform-installer-linux-amd64.tar.gz` + `SHA256SUMS.txt`.
  - Updated `Quality Gates` Go stage verifying `aegisctl` builds alongside the other 7 binaries.
  - Updated `docs/design/03-deployment-and-ops.md` documenting first-time offline installation with `aegisctl` (single-node, HA primary/worker, split-infra placement via `cluster.yaml`, and compute-node `install-agent.sh`).

- [ ] **Step 1: Update `Jenkinsfile`**

Add `aegisctl` to the Go build verification loop, add `PACK_INSTALLER` parameter, and add `Pack Air-Gapped Platform Installer` stage passing `--infra-bundle` / `--upgrade-bundle` when already produced in the same run.

- [ ] **Step 2: Update `docs/design/03-deployment-and-ops.md`**

Add concise first-time offline installer instructions covering Platform Installer (`./install.sh`, `aegisctl init/join/deploy`), Compute-Node Installer (`./install-agent.sh`), and `cluster.yaml` split-infra placement.

- [ ] **Step 3: Run full backend verification & script checks**

Run: `CGO_ENABLED=0 go test ./... && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/...` (from `backend/`) + LF check on `Jenkinsfile` and modified `.sh`/`.yml`.
Expected: All tests PASS, all 8 binaries compile cleanly.

- [ ] **Step 4: Commit**

```bash
git add Jenkinsfile docs/design/03-deployment-and-ops.md
git commit -m "ci(jenkins): add PACK_INSTALLER stage with artifact reuse and document aegisctl offline installer"
```
