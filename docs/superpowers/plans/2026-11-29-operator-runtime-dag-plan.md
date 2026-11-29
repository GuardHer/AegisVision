# Unified Operator Runtime & Single-Camera DAG Pipeline Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace AegisVision's legacy multi-runtime `runtime_key` and `(camera × algorithm_version)` task architecture with a single persistent Unified Operator Runtime per node, S3-backed standardized operator packages (`base_ai` / `task_ai` / `logic`) with schema-driven per-camera parameters, two-stage operator/pipeline scheduling, and a user-friendly Vue Pure Admin UI with Standard Mode + `@vue-flow/core` Advanced DAG editor.

**Architecture:** Each compute node runs 1 pure-Go `aegis-agent` managing 1 local persistent Python `UnifiedOperatorRuntime` (standardized CUDA/inference environment). Operators are packaged as `.aegisop.tar.gz` with self-describing `operator.yaml` (`params_schema`, `io_spec`, `depends_on`, VRAM estimates), stored in MinIO/S3, downloaded/verified by `aegis-agent`, and hot-loaded as node-level GPU singletons (`OperatorPool`) with reference-counted safe unloading. Each camera executes as 1 `camera_pipeline_task` (1 RTSP decode in `StreamPool`, common upstream operators auto-deduplicated into a shared DAG with `FrameContext`, and atomic zero-downtime hot-swap). Existing platform-side `aegis-ingest` (`internal/rules`) continues to own arming schedules, cooldown, absence heartbeat protection, and linear SOP state machines (Option A); node auto-deployment is governed by a per-node `auto_deploy_operators` switch (Option C); development-stage clean replacement with zero legacy shims.

**Tech Stack:** Go 1.23+ (pure Go, `CGO_ENABLED=0`), PostgreSQL 16 (`goose` + `sqlc` + `pgx/v5`), MinIO/S3 (`ObjectStorage`), Protobuf + gRPC (`buf`), Python 3.11+ (`grpcio`, `pyyaml`, `numpy`, `opencv-python-headless`, `pytest`), Vue 3 + TypeScript + Element Plus + `@vue-flow/core` + Vitest + `vue-i18n`.

**Spec:** [`docs/superpowers/specs/2026-11-29-operator-runtime-dag-design.md`](../specs/2026-11-29-operator-runtime-dag-design.md)

## Global Constraints

- **Pure Go, zero CGO**: `CGO_ENABLED=0` across all 6 Go services (`aegis-api`, `aegis-scheduler`, `aegis-ingest`, `aegis-ws`, `aegis-dispatcher`, `aegis-agent`); no OpenCV/FFmpeg/ONNX C bindings in Go.
- **Package isolation**: `cmd/*` contains only wiring/shutdown; `internal/domain` has zero third-party framework dependencies; the 6 service packages never directly import each other (except `ingest` → `rules`).
- **Migrations & codegen**: All DDL via `goose` in `backend/migrations/`; all SQL via `sqlc` (`make sqlc`); all `.proto` via `buf` (`make proto`); never hand-edit `gen/go/` or `aegis_runtime/pb/`.
- **Clean-slate replacement**: Remove legacy `algorithms`, `algorithm_versions`, `inference_tasks`, `runtime_keys`, and old multi-runtime routing without maintaining dual compatibility paths.
- **Real-time vs reliable separation**: Transient live frames stay in-memory → Redis Pub/Sub → `aegis-ws`; abnormal events stay in Agent SQLite WAL → PostgreSQL + S3 → RabbitMQ; MP4 recording stays async in `aegis-dispatcher`.
- **Offline zero-CDN frontend & symmetric i18n**: `@vue-flow/core` bundled locally via Vite; zero external CDN links in `web/dist/`; 100% key parity between `web/locales/zh-CN.yaml` and `web/locales/en.yaml`.
- **TDD & verification gates**: Failing test first → minimal implementation → passing test → commit; `make lint && make test`, `pytest runtime/unified-runtime/tests -v`, and `pnpm --dir web typecheck && pnpm --dir web test:unit && pnpm --dir web build`.

## Review Focus

1. **Malicious/malformed `.aegisop.tar.gz` archive**: Path traversal (`../`), symlinks, oversized extraction (`> 2GB`), or `operator.yaml` nested in a subdirectory instead of root must be rejected deterministically by both `aegis-op validate` and `aegis-api` upload (pinned in Tasks 1 & 10).
2. **Same-filename module collision across loaded operator packs**: Two operator packs both shipping `op.py` and `src/utils.py` (or two versions of `person_det`) must load into isolated `aegis_op_<version_id>` synthetic package namespaces and cleanly purge `sys.modules` on unload without clobbering each other (pinned in Task 6).
3. **Unload-while-in-use & failed hot-swap rollback**: Unloading an operator with `ref_count > 0` must fail with active pipeline references; hot-swapping a camera DAG to a cyclic graph or unloaded operator must fail atomically while keeping RTSP decoding and the previous valid DAG running unaffected (pinned in Tasks 6, 7 & 10).
4. **Shared upstream parameter & FPS reconciliation**: Two behaviors sharing `person_det` with `conf_threshold` `0.5` vs `0.3` and `target_fps` `5` vs `2` must compile into 1 `person_det` node (`conf=0.3`, `fps=5`), filter edges per branch (`0.5` vs `0.3`), throttle the slow branch at `2 FPS`, and invoke `person_det.infer` strictly once per frame (pinned in Tasks 7 & 9).
5. **Node `auto_deploy_operators` switch & VRAM reservation race**: Scheduler must never auto-deploy missing operators onto a node with `auto_deploy_operators=false`, must enforce `vram_free_mb - vram_reserved_mb >= base_vram_mb * 1.15` atomically across concurrent placements, and must record a human-readable missing-operator reason when unschedulable (pinned in Task 9).

---

## Phase 1: Operator Package Standard, Built-in Base Operators & Database Schema

### Task 1: Operator Manifest Spec, Archive Validator & `aegis-op` CLI

**Files:**
- Create: `runtime/unified-runtime/pyproject.toml`
- Create: `runtime/unified-runtime/aegis_runtime/__init__.py`
- Create: `runtime/unified-runtime/aegis_runtime/contract/__init__.py`
- Create: `runtime/unified-runtime/aegis_runtime/contract/manifest.py`
- Create: `runtime/unified-runtime/aegis_runtime/cli/__init__.py`
- Create: `runtime/unified-runtime/aegis_runtime/cli/aegis_op.py`
- Create: `backend/internal/domain/operator_manifest.go`
- Create: `backend/internal/platform/oparchive/archive.go`
- Test: `runtime/unified-runtime/tests/test_manifest_and_cli.py`
- Test: `backend/internal/platform/oparchive/archive_test.go`

**Interfaces:**
- Produces (Python):
  - `OperatorManifest`, `ParamSpec`, `PortSpec`, `DependencySpec`, `ResourceSpec` dataclasses in `aegis_runtime.contract.manifest`
  - `load_manifest(yaml_path: Path) -> OperatorManifest`
  - `validate_operator_dir(pkg_dir: Path) -> OperatorManifest`
  - `validate_archive(archive_path: Path, max_extract_bytes: int = 2 * 1024**3) -> OperatorManifest`
  - `pack_operator(src_dir: Path, out_file: Path) -> tuple[Path, str]` (returns archive path + hex SHA-256)
- Produces (Go):
  - `domain.OperatorManifest`, `domain.ParamSpec`, `domain.PortSpec`, `domain.DependencySpec`, `domain.ResourceSpec`, `domain.ValidateOperatorManifest(*OperatorManifest) error` (zero third-party imports in `internal/domain`)
  - `oparchive.ValidateOperatorArchive(r io.Reader, maxBytes int64) (*domain.OperatorManifest, string, int64, error)` (validates tar.gz security + root `operator.yaml` + `params_schema` + entrypoint existence; returns manifest, sha256, archive bytes)

- [ ] **Step 1: Write failing Python tests for manifest schema, archive security, and pack/validate CLI**
  In `runtime/unified-runtime/tests/test_manifest_and_cli.py`:
  - `test_load_valid_base_ai_manifest`: parses `person_det` YAML with `role="base_ai"`, `params_schema` (`conf_threshold`, `target_fps`, `enable_tracker`), `io_spec`, and `resources`.
  - `test_reject_invalid_param_default_out_of_range`: raises `ValueError` when `default` exceeds `max` or `key` violates `^[a-z][a-z0-9_]{1,48}$`.
  - `test_reject_archive_traversal_and_symlink`: creates `.tar.gz` with `../evil.txt` and symlink entry; `validate_archive` raises `ValueError`.
  - `test_reject_nested_root_operator_yaml`: archive with `subdir/operator.yaml` instead of root `operator.yaml` fails validation.
  - `test_pack_and_validate_roundtrip`: packs a valid operator dir (excluding `tests/`) and verifies SHA-256 + `validate_archive`.

- [ ] **Step 2: Run Python tests to verify failure**
  Run: `pytest runtime/unified-runtime/tests/test_manifest_and_cli.py -v`
  Expected: FAIL (`ModuleNotFoundError: No module named 'aegis_runtime'`).

- [ ] **Step 3: Implement Python manifest models, validator, and `aegis-op` CLI**
  - Create `runtime/unified-runtime/pyproject.toml` defining package `aegis-unified-runtime`, dependencies (`grpcio`, `protobuf`, `pyyaml`, `numpy`), and console script `aegis-op = "aegis_runtime.cli.aegis_op:main"`.
  - Implement `manifest.py` validating `role in {"base_ai", "task_ai", "logic"}`, port types in `{"image", "detections", "keypoints", "regions", "attributes", "metrics"}`, `params_schema` keys/types/bounds/`merge_strategy in {"min", "max", "or", "first", "override"}`, entrypoint `.py` existence, and safe tar inspection (no `..`, no leading `/`, no symlinks/hardlinks, bounded total size).
  - Implement `aegis_op.py` with subcommands `validate <path>` and `pack <dir> -o <archive>`.

- [ ] **Step 4: Run Python tests to verify pass**
  Run: `pytest runtime/unified-runtime/tests/test_manifest_and_cli.py -v`
  Expected: PASS (all 5 tests).

- [ ] **Step 5: Write failing Go manifest & archive validator tests**
  In `backend/internal/platform/oparchive/archive_test.go`:
  - `TestValidateOperatorArchive_Valid`: builds in-memory `.tar.gz` with root `operator.yaml` + `op.py` and asserts parsed `OperatorManifest`, non-empty SHA-256, and zero error.
  - `TestValidateOperatorArchive_RejectsPathTraversalAndSymlink`: asserts error on `../escape`, `/abs/path`, symlink, missing entrypoint, and bad `params_schema` default.

- [ ] **Step 6: Run Go test to verify failure**
  Run: `go test -race ./internal/platform/oparchive/... -run TestValidateOperatorArchive` (in `backend/`)
  Expected: FAIL (`undefined: ValidateOperatorArchive`).

- [ ] **Step 7: Implement `backend/internal/domain/operator_manifest.go` and `backend/internal/platform/oparchive/archive.go`**
  Keep `internal/domain` strictly zero third-party dependencies (pure structs + `ValidateOperatorManifest` + archive path safety checks); implement tar.gz streaming SHA-256 + `yaml.v3` decoding in `internal/platform/oparchive/archive.go`.

- [ ] **Step 8: Run Go tests and verify zero third-party imports in `internal/domain`**
  Run: `go test -race ./internal/domain/... ./internal/platform/oparchive/...` (in `backend/`)
  Expected: PASS.

- [ ] **Step 9: Commit**
  ```bash
  git add runtime/unified-runtime backend/internal/domain backend/internal/platform/oparchive
  git commit -m "feat(operators): add operator.yaml manifest spec, params_schema, archive validator, and aegis-op CLI"
  ```

---

### Task 2: PostgreSQL Clean-Slate Migration (`00003_operator_runtime_dag.sql`) & `sqlc` Queries

**Files:**
- Create: `backend/migrations/00003_operator_runtime_dag.sql`
- Delete: `backend/internal/platform/postgres/queries/algorithms.sql`
- Create: `backend/internal/platform/postgres/queries/operators.sql`
- Create: `backend/internal/platform/postgres/queries/behavior_templates.sql`
- Create: `backend/internal/platform/postgres/queries/node_deployments.sql`
- Create: `backend/internal/platform/postgres/queries/pipelines.sql`
- Modify: `backend/internal/platform/postgres/queries/tasks.sql` (replace `inference_tasks` queries with `camera_pipeline_tasks` + updated `agent_nodes` hardware profile & `auto_deploy_operators`)
- Modify: `backend/internal/platform/postgres/queries/rules.sql` (update `roi_algorithm_rules` → `camera_rules` referencing `behavior_template_id`, `pipeline_node_id`, `operator_version_id`, `node_params_override`)
- Modify: `backend/internal/platform/postgres/queries/{alarms,analytics,dashboard,datasets,sop_cycles}.sql` (replace `algorithm_version_id` / `algorithm_versions` / `algorithms` / `inference_tasks` references with `operator_version_id` / `operator_versions` / `operators` / `camera_pipeline_tasks`)
- Modify: `backend/internal/domain/constants.go` (add operator roles, deployment states, pipeline states)
- Test: `backend/internal/platform/postgres/migration_operator_dag_test.go`

**Interfaces:**
- Produces:
  - SQL tables: `operators`, `operator_versions`, `behavior_templates`, `node_operator_deployments`, `camera_pipelines`, `camera_pipeline_tasks`, `camera_rules`, updated `agent_nodes`, updated `alarms`, updated `sop_sessions`.
  - Pre-seeded default `behavior_templates` (`no_helmet_check`, `smoking_check`, `person_count`, `absence_check`, `forklift_proximity`).
  - Regenerated `backend/internal/platform/postgres/sqlcgen/*`.

- [ ] **Step 1: Write failing migration SQL & schema structure test**
  In `backend/internal/platform/postgres/migration_operator_dag_test.go`:
  - `TestMigration00003_ContainsRequiredTablesAndConstraints`: reads `migrations.FS` for `00003_operator_runtime_dag.sql`, asserts creation of `operators`, `operator_versions`, `behavior_templates`, `node_operator_deployments`, `camera_pipelines`, `camera_pipeline_tasks`, `camera_rules`, `auto_deploy_operators`, unique partial index `uq_active_pipeline_cam`, and removal of `inference_tasks`, `algorithm_versions`, `algorithms`.

- [ ] **Step 2: Run test to verify failure**
  Run: `go test -race ./internal/platform/postgres/... -run TestMigration00003` (in `backend/`)
  Expected: FAIL (`00003_operator_runtime_dag.sql` does not exist).

- [ ] **Step 3: Write `backend/migrations/00003_operator_runtime_dag.sql`**
  - `-- +goose Up`:
    - Create `operators`, `operator_versions`, `behavior_templates`, `node_operator_deployments`, `camera_pipelines`, `camera_pipeline_tasks`, `camera_rules`.
    - Alter `agent_nodes`: drop `runtime_keys`, `max_tasks`, `running_tasks`; add `arch`, `accelerator`, `gpu_model`, `cuda_version`, `runtime_api_version`, `runtime_status`, `vram_total_mb`, `vram_free_mb`, `vram_reserved_mb`, `max_video_streams`, `running_streams`, `auto_deploy_operators BOOLEAN NOT NULL DEFAULT FALSE`.
    - Alter `alarms`, `sop_sessions`, `rule_alarm_channels` to point to `camera_rules(id)` and `operator_versions(id)` + `pipeline_node_id`.
    - Drop legacy `inference_tasks`, `roi_algorithm_rules`, `algorithm_versions`, `algorithms`.
    - Seed the 5 built-in `behavior_templates` (`ON CONFLICT (template_key) DO NOTHING`).
  - `-- +goose Down`: clean rollback SQL.

- [ ] **Step 4: Update `sqlc` queries and regenerate `sqlcgen/`**
  - Create `operators.sql`, `behavior_templates.sql`, `node_deployments.sql`, `pipelines.sql`; update `tasks.sql`, `rules.sql`, `alarms.sql`, `analytics.sql`, `dashboard.sql`, `datasets.sql`, `sop_cycles.sql`; delete `algorithms.sql`.
  - Update `backend/internal/domain/constants.go` with `OperatorRoleBaseAI/TaskAI/Logic`, `DeployStatePending/Downloading/Loading/Loaded/Unloading/Unloaded/Failed`, `PipelineStateWaitingOperators`, etc.
  - Run: `sqlc generate -f sqlc.yaml` (in `backend/`).
  - Expected: zero `sqlc` errors; `backend/internal/platform/postgres/sqlcgen` compiles cleanly.

- [ ] **Step 5: Run migration & domain tests**
  Run: `go test -race ./internal/domain/... ./internal/platform/postgres/...` (in `backend/`)
  Expected: PASS.

- [ ] **Step 6: Commit**
  ```bash
  git add backend/migrations backend/internal/platform/postgres backend/internal/domain
  git commit -m "feat(db): replace legacy algorithms/inference_tasks with operator registry, node deployments, and single-camera DAG pipelines"
  ```

---

## Phase 2: gRPC Protocols, Unified Persistent Operator Runtime & Built-in Operators

### Task 3: Rewrite `agent.proto` & `runtime.proto` and Regenerate Go + Python Stubs

**Files:**
- Modify: `backend/api/proto/agent/v1/agent.proto`
- Modify: `backend/api/proto/runtime/v1/runtime.proto`
- Modify: `backend/Makefile` (point Python protoc output to `../runtime/unified-runtime/aegis_runtime/pb`)
- Regenerate: `backend/gen/go/agent/v1/*`, `backend/gen/go/runtime/v1/*`
- Regenerate: `runtime/unified-runtime/aegis_runtime/pb/{__init__.py,runtime_pb2.py,runtime_pb2_grpc.py}`

**Interfaces:**
- Produces:
  - `aegis.agent.v1.AgentGateway`: `ControlStream`, `StreamLiveFrames`, `ReportBufferedEvents` with `NodeHardwareProfile`, `LoadedOperatorStatus`, `RunningPipelineStatus`, `DeployOperatorCommand`, `UnloadOperatorCommand`, `UpsertPipelineCommand`, `RemovePipelineCommand`, `RenewLeaseCommand`, `PipelineDAGSpec`, `DAGNodeSpec`, `DAGEdgeSpec`, and `Detection.{pipeline_node_id, operator_version_id}`.
  - `aegis.runtime.v1.UnifiedOperatorRuntime`: `Health`, `LoadOperator`, `UnloadOperator`, `ListOperators`, `UpsertPipeline`, `RemovePipeline`, `RenewLease`, `StreamResults`.

- [ ] **Step 1: Rewrite `agent.proto` and `runtime.proto` per Spec Section 4.1–4.2**
  Remove all legacy `runtime_key`, `algorithm_version_id`, and `AssignTask/UpdateTask/RevokeTask` messages cleanly.

- [ ] **Step 2: Update `backend/Makefile` proto target and run `buf lint`, `buf generate`, and Python `grpc_tools.protoc`**
  Run (in `backend/`):
  - `cd api/proto && buf lint && buf generate`
  - `python -m grpc_tools.protoc -I api/proto/runtime/v1 --python_out=../runtime/unified-runtime/aegis_runtime/pb --grpc_python_out=../runtime/unified-runtime/aegis_runtime/pb api/proto/runtime/v1/runtime.proto`
  - Fix relative import in generated `runtime_pb2_grpc.py` (`from aegis_runtime.pb import runtime_pb2 as runtime__pb2`).
  Expected: zero `buf lint` warnings, both Go and Python stubs compile/import cleanly.

- [ ] **Step 3: Verify Go & Python generated stubs compile/import**
  Run: `go test ./gen/go/...` (in `backend/`) and `python -c "from aegis_runtime.pb import runtime_pb2, runtime_pb2_grpc; print('OK')"` (with `PYTHONPATH=runtime/unified-runtime`).
  Expected: PASS / `OK`.

- [ ] **Step 4: Commit**
  ```bash
  git add backend/api/proto backend/gen/go backend/Makefile runtime/unified-runtime/aegis_runtime/pb
  git commit -m "feat(proto): replace agent/runtime gRPC contracts with operator deployment and single-camera DAG pipeline RPCs"
  ```

---

### Task 4: Unified Runtime Contract Layer & `StreamPool`

**Files:**
- Create: `runtime/unified-runtime/aegis_runtime/contract/models.py`
- Create: `runtime/unified-runtime/aegis_runtime/contract/operator.py`
- Modify: `runtime/unified-runtime/aegis_runtime/contract/__init__.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/__init__.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/config.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/stream_pool.py`
- Test: `runtime/unified-runtime/tests/test_contract_and_stream_pool.py`

**Interfaces:**
- Produces:
  - `Point`, `ROI`, `Detection`, `Frame` (with `crop_bbox(bbox)` + cached `encode_jpeg(quality)`), `FrameContext`, `NodeConfig`, `OperatorLoadContext` (all with full Chinese docstrings).
  - `BaseAIOperator` (`thread_safe = False`, `load(load_ctx)`, `infer(ctx, inputs, node_cfg) -> dict[str, Any]`, `unload()`).
  - `BaseLogicOperator` (`init(camera_id, node_cfg)`, `process(ctx, inputs) -> dict[str, Any]`, `reset()`).
  - `StreamPool` (`acquire(camera_id, stream_url, protocol)`, `refresh_url(camera_id, new_url)`, `read_latest(camera_id) -> Frame | None`, `release(camera_id)`, `active_count() -> int`, injectable `FrameSourceFactory` for deterministic tests).

- [ ] **Step 1: Write failing tests for contract models & `StreamPool`**
  In `runtime/unified-runtime/tests/test_contract_and_stream_pool.py`:
  - `test_frame_crop_bbox_and_cached_jpeg`: verifies normalized bbox cropping with clamping and single JPEG encode caching per frame.
  - `test_stream_pool_single_decoder_and_latest_frame_overwrite`: verifies `acquire` creates 1 source per `camera_id`, newer frames overwrite older buffered frames, and `refresh_url` swaps URL only when changed without losing the slot.
  - `test_stream_pool_returns_none_while_reconnecting`: verifies `read_latest` returns `None` when source yields `None` (preventing false absence heartbeats).

- [ ] **Step 2: Run tests to verify failure**
  Run: `pytest runtime/unified-runtime/tests/test_contract_and_stream_pool.py -v`
  Expected: FAIL.

- [ ] **Step 3: Implement `contract/models.py`, `contract/operator.py`, `core/config.py`, `core/stream_pool.py`**
  Carry over proven coordinate clamping, ray-casting `ROI.contains_point`, and `Detection.from_xyxy_pixels` helpers with complete Chinese docstrings.

- [ ] **Step 4: Run tests to verify pass**
  Run: `pytest runtime/unified-runtime/tests/test_contract_and_stream_pool.py -v`
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add runtime/unified-runtime/aegis_runtime/contract runtime/unified-runtime/aegis_runtime/core runtime/unified-runtime/tests/test_contract_and_stream_pool.py
  git commit -m "feat(runtime): add unified operator contract models, base classes, and single-camera StreamPool"
  ```

---

### Task 5: Built-in Base, Task & Logic Operator Packs (`runtime/builtin-operators/`)

**Files:**
- Create: `runtime/builtin-operators/person_det/{operator.yaml,op.py}`
- Create: `runtime/builtin-operators/vehicle_det/{operator.yaml,op.py}`
- Create: `runtime/builtin-operators/helmet_cls/{operator.yaml,op.py}`
- Create: `runtime/builtin-operators/smoking_cls/{operator.yaml,op.py}`
- Create: `runtime/builtin-operators/person_vehicle_dist/{operator.yaml,op.py}`
- Test: `runtime/unified-runtime/tests/test_builtin_operators.py`

**Interfaces:**
- Consumes: `aegis_runtime.contract` (Task 4), `validate_operator_dir` & `pack_operator` (Task 1).
- Produces: 5 validated, packable operator directories adhering strictly to Spec Section 2.2 (each supports real ONNX/YOLO weights if placed in `weights/` AND deterministic CPU mock inference when `mock_mode=true` or weights absent, so CI/dev can run full E2E pipelines without GPU).

- [ ] **Step 1: Write failing tests validating & executing all 5 built-in operator packages**
  In `runtime/unified-runtime/tests/test_builtin_operators.py`:
  - `test_all_builtin_operators_pass_manifest_validation_and_pack`: iterates all 5 directories, runs `validate_operator_dir` and `pack_operator` + `validate_archive`.
  - `test_person_det_feeds_helmet_and_smoking_and_distance`: runs `person_det` + `vehicle_det` → `helmet_cls`, `smoking_cls`, `person_vehicle_dist`, asserting normalized bboxes, inherited `track_id`, `params_schema` overrides (`conf_threshold`, `head_crop_ratio`, `min_distance_norm`), and `is_abnormal` flags.

- [ ] **Step 2: Run tests to verify failure**
  Run: `pytest runtime/unified-runtime/tests/test_builtin_operators.py -v`
  Expected: FAIL.

- [ ] **Step 3: Implement all 5 built-in operator packages**
  Each `operator.yaml` declares full Chinese/English `params_schema`, `io_spec`, `depends_on`, and `resources`; each `op.py` uses `BaseAIOperator` (`person_det`, `vehicle_det`, `helmet_cls`, `smoking_cls`) or `BaseLogicOperator` (`person_vehicle_dist`).

- [ ] **Step 4: Run tests to verify pass**
  Run: `pytest runtime/unified-runtime/tests/test_builtin_operators.py -v`
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add runtime/builtin-operators runtime/unified-runtime/tests/test_builtin_operators.py
  git commit -m "feat(operators): add 5 built-in base_ai, task_ai, and logic operator packages"
  ```

---

### Task 6: Unified Runtime `OperatorPool` & `gpu_monitor` (Isolated Hot-Load + Ref-Count Safe Unload)

**Files:**
- Create: `runtime/unified-runtime/aegis_runtime/core/gpu_monitor.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/operator_pool.py`
- Test: `runtime/unified-runtime/tests/test_operator_pool.py`

**Interfaces:**
- Consumes: `validate_operator_dir`, `BaseAIOperator`, `BaseLogicOperator`, `OperatorLoadContext`.
- Produces:
  - `GPUInfo` + `sample_hardware_profile(device: str) -> GPUInfo` + `sample_used_vram_mb(device: str) -> int`
  - `LoadedOperatorEntry` (`operator_version_id`, `manifest`, `ai_instance`, `logic_cls`, `lock`, `ref_count`, `actual_vram_mb`, `state`, `error_message`)
  - `OperatorPool`: `load_operator(version_id: str, package_dir: Path) -> LoadedOperatorEntry`, `unload_operator(version_id: str) -> None`, `acquire_refs(version_ids: Iterable[str]) -> None`, `release_refs(version_ids: Iterable[str]) -> None`, `get(version_id: str) -> LoadedOperatorEntry`, `list_operators() -> list[LoadedOperatorEntry]`

- [ ] **Step 1: Write failing tests for namespace isolation, ref-counting, and safe unload**
  In `runtime/unified-runtime/tests/test_operator_pool.py`:
  - `test_load_two_operators_with_same_filenames_isolated` (**Review Focus #2**): loads two distinct operator packs that both define `op.py` + `src/helper.py` with different return values; verifies neither clobbers the other in `sys.modules` and both return their own values.
  - `test_unload_rejected_when_ref_count_positive_and_purges_modules_when_zero` (**Review Focus #3**): `acquire_refs([v1])` → `unload_operator(v1)` raises `RuntimeError("in use")` → `release_refs([v1])` → `unload_operator(v1)` calls `unload()`, removes all `aegis_op_<v1>*` keys from `sys.modules`, and deletes entry.
  - `test_acquire_refs_atomic_rollback_on_missing`: acquiring `[v1, missing]` leaves `v1.ref_count == 0`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `pytest runtime/unified-runtime/tests/test_operator_pool.py -v`
  Expected: FAIL.

- [ ] **Step 3: Implement `gpu_monitor.py` and `operator_pool.py`**
  Synthesize isolated root package module `aegis_op_<sanitized_version_id>` with `__path__ = [str(package_dir)]` in `sys.modules`, load entrypoint module under that synthetic namespace so package-internal relative imports work cleanly, and track exact `sys.modules` keys for cleanup on unload.

- [ ] **Step 4: Run tests to verify pass**
  Run: `pytest runtime/unified-runtime/tests/test_operator_pool.py -v`
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add runtime/unified-runtime/aegis_runtime/core/gpu_monitor.py runtime/unified-runtime/aegis_runtime/core/operator_pool.py runtime/unified-runtime/tests/test_operator_pool.py
  git commit -m "feat(runtime): implement namespace-isolated OperatorPool with VRAM tracking and ref-counted safe unload"
  ```

---

### Task 7: DAG Compiler, `CameraDAGRunner` (6-Step Atomic Hot-Swap), `ResultBus`, `LeaseWatchdog` & gRPC Server

**Files:**
- Create: `runtime/unified-runtime/aegis_runtime/core/dag_compiler.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/pipeline_runner.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/pipeline_manager.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/result_bus.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/lease_watchdog.py`
- Create: `runtime/unified-runtime/aegis_runtime/core/server.py`
- Create: `runtime/unified-runtime/aegis_runtime/__main__.py`
- Test: `runtime/unified-runtime/tests/test_dag_runtime_e2e.py`
- Delete: `runtime/python-sdk/` (clean-slate replacement once new runtime tests pass!)

**Interfaces:**
- Consumes: `StreamPool`, `OperatorPool`, `runtime_pb2`, `runtime_pb2_grpc`.
- Produces:
  - `CompiledDAG`, `compile_dag(spec: PipelineSpec, operator_pool: OperatorPool) -> CompiledDAG` (cycle check, port type check, Kahn topological order).
  - `CameraPipelineManager`: `upsert_pipeline(spec)`, `remove_pipeline(camera_id, reason)`, `renew_lease(camera_id, lease_id, ttl, refreshed_url)`, `list_pipelines()`, `stop_all()`.
  - `UnifiedRuntimeServer` exposing `UnifiedOperatorRuntime` gRPC service with graceful `SIGINT/SIGTERM` shutdown.

- [ ] **Step 1: Write failing tests covering shared inference, per-camera params, 6-step hot-swap, lease expiry, and gRPC server**
  In `runtime/unified-runtime/tests/test_dag_runtime_e2e.py`:
  - `test_shared_base_operator_executes_once_per_frame_with_branch_filter_and_throttle` (**Review Focus #4**): 1 camera DAG with `person_det` → `helmet_cls` (`conf=0.5`, `5 FPS`) and `smoking_cls` (`conf=0.3`, `2 FPS`). Verifies `person_det.infer` call count equals frame count (NOT 2×), edge confidence filtering passes correct subsets, and `smoking_cls` runs throttled.
  - `test_two_cameras_share_one_ai_operator_instance_with_different_params`: Camera 1 (`head_crop_ratio=0.35`) and Camera 2 (`head_crop_ratio=0.45`) share `id(op)` in `OperatorPool` (`ref_count == 2`) while receiving their distinct `node_cfg`.
  - `test_hot_swap_keeps_stream_alive_and_rolls_back_on_error` (**Review Focus #3**): `upsert_pipeline(cam1, v2)` updates DAG without calling `StreamPool.release`, releases old unused operator refs; `upsert_pipeline(cam1, cyclic_or_missing_op)` returns error while `v2` continues emitting frames unaffected and `cam2` never pauses.
  - `test_lease_watchdog_revokes_expired_pipeline_and_releases_refs`: expired lease stops runner, releases stream, drops `ref_count` back to `0`.
  - `test_grpc_server_load_upsert_stream_unload_roundtrip`: starts real gRPC server on ephemeral port (`127.0.0.1:0`), calls `Health`, `LoadOperator`, `UpsertPipeline`, receives `PipelineFrameResult` (including 1s empty heartbeat), `RemovePipeline`, `UnloadOperator`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `pytest runtime/unified-runtime/tests/test_dag_runtime_e2e.py -v`
  Expected: FAIL.

- [ ] **Step 3: Implement `dag_compiler.py`, `pipeline_runner.py`, `pipeline_manager.py`, `result_bus.py`, `lease_watchdog.py`, `server.py`, `__main__.py`**
  Implement the exact 6-step atomic hot-swap sequence from Spec Section 5.2(3), per-node exception isolation, single-JPEG-per-frame encoding on abnormal detections, and bounded drop-oldest `ResultBus`.

- [ ] **Step 4: Run full Python test suite & remove obsolete `runtime/python-sdk`**
  Run: `pytest runtime/unified-runtime/tests -v`
  Expected: ALL PASS.
  Remove `runtime/python-sdk/` and update `AGENTS.md` pytest command reference in Task 14.

- [ ] **Step 5: Commit**
  ```bash
  git add runtime/
  git commit -m "feat(runtime): implement Unified Operator Runtime with shared DAG execution, zero-downtime hot-swap, and gRPC server"
  ```

---

## Phase 3: Backend Services (`aegis-agent`, `aegis-scheduler`, `aegis-ingest`, `aegis-api`)

### Task 8: `aegis-agent` Upgrade (Hardware Telemetry, S3 Operator Downloader/Cache & Single Runtime Proxy)

**Files:**
- Delete: `backend/internal/agent/runtime_manager.go`, `backend/internal/agent/runtime_manager_test.go`
- Create: `backend/internal/agent/operator_cache.go`
- Create: `backend/internal/agent/operator_cache_test.go`
- Create: `backend/internal/agent/unified_runtime_client.go`
- Modify: `backend/internal/agent/metrics.go`, `metrics_linux.go`, `metrics_windows.go`, `metrics_other.go` (report `NodeHardwareProfile`: arch, accelerator, GPU model, total/free VRAM, max streams)
- Modify: `backend/internal/agent/agent.go`, `agent_test.go`
- Modify: `backend/cmd/aegis-agent/main.go` (config switches from `runtimes: map[string]addr` to single `runtime_addr`, `operator_cache_dir`, `max_video_streams`)

**Interfaces:**
- Consumes: `agentv1`, `runtimev1` (Task 3), `domain.ValidateArchiveEntries` (Task 1).
- Produces:
  - `OperatorCache.EnsureDownloaded(ctx, versionID, downloadURL, expectedSHA256) (localDir string, err error)` (atomic `.tmp` download, SHA-256 verification, safe extraction with traversal/symlink guard, LRU eviction of unreferenced dirs).
  - `Agent` handling `DeployOperatorCommand`, `UnloadOperatorCommand`, `UpsertPipelineCommand`, `RemovePipelineCommand`, `RenewLeaseCommand`, and Runtime health recovery replay.

- [ ] **Step 1: Write failing tests for `OperatorCache` and upgraded `Agent`**
  - `operator_cache_test.go`: `TestOperatorCache_DownloadVerifyExtractAndCacheHit`, `TestOperatorCache_RejectsSHA256Mismatch`, `TestOperatorCache_RejectsPathTraversal`.
  - `agent_test.go`: `TestAgent_DeployOperatorDownloadsAndCallsLoadOperator`, `TestAgent_UpsertPipelineForwardsAndStreamsFrames`, `TestAgent_ReplaysLoadedOperatorsAndPipelinesAfterRuntimeRestart`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test -race ./internal/agent/...` (in `backend/`)
  Expected: FAIL.

- [ ] **Step 3: Implement `operator_cache.go`, `unified_runtime_client.go`, hardware metrics, `agent.go`, and `cmd/aegis-agent/main.go`**

- [ ] **Step 4: Run tests to verify pass**
  Run: `go test -race ./internal/agent/...` (in `backend/`)
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add backend/internal/agent backend/cmd/aegis-agent
  git commit -m "feat(agent): upgrade aegis-agent to single Unified Runtime proxy with SHA-256 S3 operator cache and replay recovery"
  ```

---

### Task 9: DAG Auto-Merge Compiler & `aegis-scheduler` Two-Stage Reconciler

**Files:**
- Create: `backend/internal/scheduler/dag_builder.go`
- Create: `backend/internal/scheduler/dag_builder_test.go`
- Modify: `backend/internal/scheduler/planner.go`, `planner_test.go`
- Modify: `backend/internal/scheduler/reconciler.go`, `reconciler_test.go`
- Modify: `backend/internal/scheduler/postgres_state.go`
- Modify: `backend/cmd/aegis-scheduler/main.go`

**Interfaces:**
- Consumes: `sqlcgen` (Task 2), `domain.OperatorManifest` (Task 1), `storage.ObjectStorage.PresignGet` (add `PresignGet(ctx, key, ttl)` to `ObjectStorage` if not already present!).
- Produces:
  - `CompileStandardPipeline(rois []ROIInfo, rules []CameraRuleInfo, templates map[uuid.UUID]BehaviorTemplateInfo, opVersions map[uuid.UUID]OperatorVersionInfo) (*CompiledPipelinePlan, error)` (auto-resolves `depends_on`, merges common upstream operators by `(operator_version_id, upstream_ids)`, merges `params_schema` by `merge_strategy` (`min`/`max`/`or`), assigns edge filters & branch `max_fps`, returns `dedup_saved_count` summary).
  - `PlanDeploymentsAndPipelines(in TwoStagePlanInput) TwoStagePlanOutput`:
    - Stage 1: Operator deployment reconciliation (hardware match + `vram_free_mb - vram_reserved_mb >= base_vram_mb * 1.15` reservation ledger + `ref_count == 0` unload check).
    - Stage 2: Single-camera pipeline reconciliation (`pinned` > 100% operator hit > `auto_deploy_operators == true` least-missing-ops > stickiness > least-load; clear `UnassignedReason` when blocked).

- [ ] **Step 1: Write failing tests for DAG auto-merge compiler and two-stage scheduler planner**
  - `dag_builder_test.go`:
    - `TestCompileStandardPipeline_MergesSharedBasePersonDet` (**Review Focus #4**): helmet rule (`conf=0.5`, `5 FPS`, ROI-A) + smoking rule (`conf=0.3`, `2 FPS`, ROI-B) → produces 1 shared `person_det` node (`conf=0.3`, `target_fps=5`), 2 branch nodes with distinct `min_confidence` & `roi_ids` and `smoking.max_fps=2`, `dedup_saved_count=1`.
  - `planner_test.go`:
    - `TestPlanner_RespectsNodeAutoDeploySwitch` (**Review Focus #5**): node with `auto_deploy_operators=false` and missing `helmet_cls` is NOT scheduled and emits readable `UnassignedReason`; enabling `auto_deploy_operators=true` creates `deploy_source="auto"` deployment and sets pipeline state `waiting_operators`.
    - `TestPlanner_VRAMReservationPreventsOvercommit` (**Review Focus #5**): 2 concurrent operator deployments totaling `> available/1.15` only admit the first and defer the second.
    - `TestPlanner_BlocksUnloadWhenOperatorReferenced`: deployment `desired_state=unloaded` is held while `ref_count > 0`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test -race ./internal/scheduler/...` (in `backend/`)
  Expected: FAIL.

- [ ] **Step 3: Implement `dag_builder.go`, two-stage `planner.go`, `reconciler.go`, `postgres_state.go`, and `storage.PresignGet` if needed**

- [ ] **Step 4: Run tests to verify pass**
  Run: `go test -race ./internal/scheduler/... ./internal/platform/storage/...` (in `backend/`)
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add backend/internal/scheduler backend/internal/platform/storage backend/cmd/aegis-scheduler
  git commit -m "feat(scheduler): add DAG common-prefix compiler and two-stage operator/pipeline reconciler with VRAM reservation"
  ```

---

### Task 10: `aegis-ingest` Pipeline-Node Routing & `aegis-api` Operator/Pipeline REST APIs

**Files:**
- Modify: `backend/internal/ingest/{gateway.go,gateway_test.go,processor.go,postgres_repo.go,sop_ingest_test.go,processor_throttle_test.go,auto_route_test.go}`
- Modify: `backend/internal/rules/{engine.go,engine_test.go,sop.go,sop_test.go}` (match detections to `camera_rules` by `pipeline_node_id` / `operator_version_id` while keeping all existing ROI, consecutive-frame, cooldown, absence heartbeat, and SOP state-machine logic intact!)
- Delete: `backend/internal/api/handlers_algorithms.go`
- Create: `backend/internal/api/handlers_operators.go` (CRUD operators, multipart `.aegisop.tar.gz` upload + validation + S3 put, version status/params update, behavior templates CRUD)
- Create: `backend/internal/api/handlers_pipelines.go` (`GET/PUT /cameras/:id/pipeline`, `POST /cameras/:id/pipeline/compile-preview`, DAG cycle & port validation)
- Modify: `backend/internal/api/handlers_nodes_tasks.go` (node hardware profile, `PATCH /nodes/:nodeId` for `status` + `auto_deploy_operators`, `GET /nodes/:nodeId/operators`, `POST /nodes/:nodeId/operators/{deploy,unload}`, `GET /nodes/compatibility`, `GET /tasks` returning `camera_pipeline_tasks`)
- Modify: `backend/internal/api/{handlers_rules.go,handlers_alarms.go,handlers_analytics.go,handlers_dashboard.go,handlers_datasets.go,router.go,handlers_crud_test.go}`
- Create: `backend/internal/api/handlers_operators_test.go`

**Interfaces:**
- Consumes: `oparchive` (Task 1), `sqlcgen` (Task 2), `agentv1` (Task 3), `scheduler.CompileStandardPipeline` (Task 9).
- Produces: Complete REST APIs matching Spec Section 4.3 and `aegis-ingest` routing detections from multi-branch camera pipelines cleanly into per-rule evaluation & SOP sessions.

- [ ] **Step 1: Write failing tests for `aegis-ingest` pipeline-node routing and `aegis-api` operator upload/deploy/pipeline handlers**
  - `backend/internal/ingest/gateway_test.go`: verifies `DetectionFrame` containing mixed detections from `n_helmet` (`no_helmet`) and `n_smoking` (`smoking`) triggers only their respective `camera_rules` and writes `operator_version_id` + `pipeline_node_id` on `alarms`.
  - `backend/internal/api/handlers_operators_test.go`:
    - `TestUploadOperatorVersion_ValidArchiveStoresInS3AndParsesParamsSchema`
    - `TestUploadOperatorVersion_RejectsTraversalArchiveWith400` (**Review Focus #1**)
    - `TestUnloadNodeOperator_Returns409WithCameraListWhenReferenced` (**Review Focus #3**)
    - `TestPutCameraPipeline_RejectsCycleAndIncrementsConfigVersion`

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test -race ./internal/rules/... ./internal/ingest/... ./internal/api/...` (in `backend/`)
  Expected: FAIL.

- [ ] **Step 3: Implement `rules`, `ingest`, and `api` upgrades and update `cmd/aegis-{ingest,api}/main.go`**

- [ ] **Step 4: Run full backend verification gate**
  Run (in `backend/`):
  - `go test -race ./...`
  - `golangci-lint run ./...`
  - `CGO_ENABLED=0 go build ./cmd/...`
  Expected: ALL PASS with zero lint or race warnings.

- [ ] **Step 5: Commit**
  ```bash
  git add backend/
  git commit -m "feat(backend): complete operator registry APIs, node deployment endpoints, pipeline hot-update, and ingest routing"
  ```

---

## Phase 4: Vue Pure Admin Frontend & Documentation Sync

### Task 11: Frontend API Types, Symmetric i18n, Label Formatters & `OperatorParamsForm.vue`

**Files:**
- Modify: `web/package.json` (install `@vue-flow/core`, `@vue-flow/background`, `@vue-flow/controls`)
- Modify: `web/src/api/aegis.ts` (replace legacy `Algorithm*` / `InferenceTaskItem` with `OperatorItem`, `OperatorVersionItem`, `ParamSpec`, `BehaviorTemplateItem`, `AgentNodeItem`, `NodeOperatorDeploymentItem`, `CameraPipelineItem`, `CameraPipelineTaskItem`, `CameraRuleItem`, and all new API functions)
- Modify: `web/src/utils/aegisLabels.ts`, `web/src/utils/__tests__/aegisLabels.spec.ts` (add `formatOperatorRole`, `formatDeployState`, `formatPipelineState`, `formatAccelerator`, plus `forklift_proximity` label)
- Modify: `web/locales/zh-CN.yaml` & `web/locales/en.yaml` (full symmetric keys for `aegis.operators.*`, `aegis.nodes.*`, `aegis.pipelines.*`, `aegis.enums.operatorRole.*`, `aegis.enums.deployState.*`, `aegis.enums.pipelineState.*`)
- Create: `web/src/components/aegis/OperatorParamsForm.vue`
- Test: `web/src/components/aegis/__tests__/OperatorParamsForm.spec.ts`

**Interfaces:**
- Produces:
  - `<OperatorParamsForm :schema="ParamSpec[]" v-model="Record<string, any>" />` rendering Element Plus controls (`el-slider` / `el-input-number` / `el-switch` / `el-select` / `el-input`) with localized label, unit suffix, description tooltip, min/max clamping, and optional collapsible raw JSON debug drawer.

- [ ] **Step 1: Install `@vue-flow/core`, `@vue-flow/background`, `@vue-flow/controls` locally in `web/`**
  Run: `pnpm --dir web add @vue-flow/core @vue-flow/background @vue-flow/controls`

- [ ] **Step 2: Write failing unit tests for `OperatorParamsForm.vue` and new `aegisLabels` formatters**
  In `web/src/components/aegis/__tests__/OperatorParamsForm.spec.ts`:
  - Renders `number` (slider/number), `integer` (with `px`/`FPS` unit), `boolean` (switch), `select` (options) from `params_schema`, displays localized Chinese/English labels, and emits updated `modelValue` without any raw JSON textarea required.

- [ ] **Step 3: Run unit test to verify failure**
  Run: `pnpm --dir web test:unit src/components/aegis/__tests__/OperatorParamsForm.spec.ts`
  Expected: FAIL.

- [ ] **Step 4: Implement `api/aegis.ts`, `aegisLabels.ts`, `zh-CN.yaml` & `en.yaml`, and `OperatorParamsForm.vue`**

- [ ] **Step 5: Run unit tests & i18n parity check**
  Run: `pnpm --dir web test:unit src/components/aegis/__tests__/OperatorParamsForm.spec.ts src/utils/__tests__/aegisLabels.spec.ts`
  Expected: PASS.

- [ ] **Step 6: Commit**
  ```bash
  git add web/package.json web/pnpm-lock.yaml web/src/api web/src/utils web/src/components/aegis web/locales
  git commit -m "feat(web): add operator/pipeline API types, i18n keys, and schema-driven OperatorParamsForm component"
  ```

---

### Task 12: Operator Registry & Behavior Templates Page (`views/operators/index.vue`)

**Files:**
- Delete: `web/src/views/algorithms/index.vue`
- Create: `web/src/views/operators/index.vue`
- Modify: `web/src/router/modules/aegis.ts` (replace `/algorithms` route with `/operators`, menu title `算子仓库` / `Operator Registry`)
- Test: `web/src/views/operators/__tests__/operators.spec.ts`

**Interfaces:**
- Consumes: `api/aegis.ts` operator/template/node APIs, `aegisLabels.ts`, `OperatorParamsForm.vue`.
- Produces: User-friendly Operator Registry page with:
  - Tab 1 (算子包管理): Role filter pills (`全部` / `基础算法` / `专项识别` / `逻辑融合`), dependency badges (`依赖基础算法：人体检测`), readable supported behavior labels, expandable version sub-table (hardware tag, `base_vram_mb + per_stream_vram_mb`, SHA-256 short hash, 30d FP rate), drag-and-drop `.aegisop.tar.gz` upload modal with auto-parsed manifest + `params_schema` preview, and "一键部署到节点" drawer showing hardware compatibility & VRAM before/after progress bars.
  - Tab 2 (行为模板): CRUD for business-readable behavior templates used by Camera Standard Mode.

- [ ] **Step 1: Write failing component test `web/src/views/operators/__tests__/operators.spec.ts`**
  Asserts role filter (`base_ai` / `task_ai` / `logic`), dependency display, deploy drawer disables incompatible / insufficient-VRAM nodes with clear reason, and triggers `deployNodeOperators` for compatible selected nodes.

- [ ] **Step 2: Run test to verify failure**
  Run: `pnpm --dir web test:unit src/views/operators/__tests__/operators.spec.ts`
  Expected: FAIL.

- [ ] **Step 3: Implement `web/src/views/operators/index.vue` and update router**

- [ ] **Step 4: Run test to verify pass**
  Run: `pnpm --dir web test:unit src/views/operators/__tests__/operators.spec.ts`
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add web/src/views/operators web/src/views/algorithms web/src/router
  git commit -m "feat(web): replace algorithms page with Operator Registry, package upload preview, VRAM deploy drawer, and behavior templates"
  ```

---

### Task 13: Nodes & Single-Camera Pipeline Tasks Page (`views/nodes/index.vue`)

**Files:**
- Modify: `web/src/views/nodes/index.vue`
- Test: `web/src/views/nodes/__tests__/nodes.spec.ts`

**Interfaces:**
- Consumes: `listNodes`, `updateNodeConfig` (`status` + `auto_deploy_operators`), `listNodeOperators`, `deployNodeOperators`, `unloadNodeOperator`, `listPipelineTasks`, `reschedulePipelineTask`.
- Produces:
  - Tab 1 (算力主机与算子部署): Hardware profile (`arch · GPU`), stream capacity (`running_streams / max_video_streams`), 3-segment VRAM bar (`used / reserved / free`), per-node `允许自动按需拉取算子` switch (`auto_deploy_operators`), and "已加载算子" drawer showing actual VRAM, ref-count (`被 N 路摄像头使用`), and disabled unload button with active camera tooltip when `ref_count > 0`.
  - Tab 2 (摄像头管道任务): 1 row per camera pipeline showing assigned node, `config_version`, readable operator chain summary (e.g., `人体检测(共享) → 安全帽识别、抽烟识别`), lease/frame timestamps, waiting-operator warning with one-click jump to deploy missing operators.

- [ ] **Step 1: Write failing test `web/src/views/nodes/__tests__/nodes.spec.ts`**
  Asserts `auto_deploy_operators` switch calls `updateNodeConfig`, loaded-operators drawer disables unload when `ref_count > 0`, and pipeline tab displays 1 row per camera with operator chain summary.

- [ ] **Step 2: Run test to verify failure**
  Run: `pnpm --dir web test:unit src/views/nodes/__tests__/nodes.spec.ts`
  Expected: FAIL.

- [ ] **Step 3: Upgrade `web/src/views/nodes/index.vue`**

- [ ] **Step 4: Run test to verify pass**
  Run: `pnpm --dir web test:unit src/views/nodes/__tests__/nodes.spec.ts`
  Expected: PASS.

- [ ] **Step 5: Commit**
  ```bash
  git add web/src/views/nodes
  git commit -m "feat(web): upgrade nodes page with hardware/VRAM telemetry, auto-deploy switch, ref-counted operators drawer, and camera pipeline tasks"
  ```

---

### Task 14: Camera ROI & Dual-Mode Pipeline Config Page (`@vue-flow/core`) + Docs Sync + Full Verification Gate

**Files:**
- Create: `web/src/components/aegis/PipelineDagEditor.vue` (`@vue-flow/core` interactive DAG editor: left grouped operator palette `基础算法`/`专项识别`/`逻辑融合`, center canvas with typed colored ports + cycle/port validation + auto-layout, right inspector panel using `OperatorParamsForm.vue` + ROI/FPS/rule bindings, top compatibility check button)
- Modify: `web/src/views/cameras/config.vue` (Standard Mode with behavior template picker + `OperatorParamsForm.vue` + shared-base-algorithm deduplication preview banner + toggle to Advanced `@vue-flow/core` DAG Mode + zero-downtime hot-update toast)
- Modify: `web/src/views/cameras/__tests__/config.spec.ts`
- Modify: `web/src/views/{analytics,alarms,dashboard,datasets}/index.vue` (if any field name shifted from `algorithm_version_id` to `operator_version_id`)
- Modify: `DESIGN.md`, `AGENTS.md`, `docs/design/01-database-and-storage.md`, `docs/design/02-protocols-and-apis.md`, `docs/design/03-deployment-and-ops.md`, `docs/design/04-go-coding-standards.md`

**Interfaces:**
- Consumes: `OperatorParamsForm.vue` (Task 11), `compilePipelinePreview`, `getCameraPipeline`, `saveCameraPipeline`, `checkNodesCompatibility`, `listOperators`, `listBehaviorTemplates`.

- [ ] **Step 1: Write failing tests for Standard Mode deduplication preview & Advanced DAG Editor**
  In `web/src/views/cameras/__tests__/config.spec.ts`:
  - `test_standard_mode_renders_schema_params_and_shared_base_banner`: adding 2 behaviors (`no_helmet_check` + `smoking_check`) calls `compilePipelinePreview`, renders dynamic `OperatorParamsForm` controls (no raw JSON), and displays the shared `人体检测` reuse summary banner.
  - `test_advanced_mode_mounts_dag_editor_and_blocks_cyclic_or_mismatched_edges`: validates port type mismatch (`image` → `detections`) and cycle prevention in `PipelineDagEditor.vue`.

- [ ] **Step 2: Run test to verify failure**
  Run: `pnpm --dir web test:unit src/views/cameras/__tests__/config.spec.ts`
  Expected: FAIL.

- [ ] **Step 3: Implement `PipelineDagEditor.vue`, upgrade `views/cameras/config.vue`, and align any remaining views**

- [ ] **Step 4: Sync authoritative architecture docs (`DESIGN.md`, `AGENTS.md`, `docs/design/01~04`)**

- [ ] **Step 5: Run full repository verification gates**
  - Backend: `make lint && make test && CGO_ENABLED=0 go build ./cmd/...` (in `backend/`)
  - Runtime: `pytest runtime/unified-runtime/tests -v`
  - Frontend: `pnpm --dir web typecheck && pnpm --dir web test:unit && pnpm --dir web build`
  - Verify `zh-CN.yaml` / `en.yaml` 100% key parity (`missEn: [], missZh: []`) and `ZERO_CDN_OK` in `web/dist/`.

- [ ] **Step 6: Commit & push**
  ```bash
  git add web/ DESIGN.md AGENTS.md docs/design/
  git commit -m "feat(web): add dual-mode camera pipeline config with @vue-flow/core DAG editor and sync architecture docs"
  git push origin master
  ```
