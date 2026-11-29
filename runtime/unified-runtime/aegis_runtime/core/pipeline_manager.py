"""多摄像头管道生命周期管理器（CameraPipelineManager）：实现 6 步不断流原子热更新。"""

from __future__ import annotations

import threading
from dataclasses import dataclass

from aegis_runtime.core.dag_compiler import PipelineSpec, compile_dag
from aegis_runtime.core.lease_watchdog import LeaseWatchdog
from aegis_runtime.core.operator_pool import OperatorPool
from aegis_runtime.core.pipeline_runner import CameraDAGRunner
from aegis_runtime.core.result_bus import ResultBus
from aegis_runtime.core.stream_pool import StreamPool


@dataclass(frozen=True)
class PipelineStatusSnapshot:
    task_id: str
    camera_id: str
    config_version: int
    actual_state: str
    error_message: str


class CameraPipelineManager:
    def __init__(
        self,
        operator_pool: OperatorPool,
        stream_pool: StreamPool,
        result_bus: ResultBus,
        lease_scan_interval_s: float = 2.0,
    ) -> None:
        self._operator_pool = operator_pool
        self._stream_pool = stream_pool
        self._result_bus = result_bus
        self._lock = threading.RLock()
        self._runners: dict[str, CameraDAGRunner] = {}
        self._watchdog = LeaseWatchdog(
            scan_interval_s=lease_scan_interval_s,
            on_expired=self._on_lease_expired,
        )

    def _on_lease_expired(self, camera_id: str) -> None:
        self.remove_pipeline(camera_id, reason="lease_expired")

    def upsert_pipeline(self, spec: PipelineSpec) -> None:
        """新建或对已存在摄像头执行 6 步不断流原子热更新。"""
        # Step 1: Validate & compile DAG (cycle, port types, operator existence) + init logic ops.
        compiled = compile_dag(spec, self._operator_pool)
        # Step 2: Atomically acquire operator references before touching any running pipeline.
        try:
            self._operator_pool.acquire_refs(compiled.operator_version_ids)
        except Exception:
            compiled.teardown_logic()
            raise

        old_graph = None
        try:
            with self._lock:
                existing = self._runners.get(spec.camera_id)
                if existing is not None:
                    # Step 3/4: Keep StreamPool running; only refresh URL if changed & swap DAG atomically.
                    self._stream_pool.refresh_url(spec.camera_id, spec.stream_url)
                    old_graph = existing.swap_graph(compiled)
                    self._watchdog.register(spec.camera_id, spec.lease_id, spec.lease_ttl_seconds)
                else:
                    self._stream_pool.acquire(spec.camera_id, spec.stream_url, spec.stream_protocol)
                    runner = CameraDAGRunner(
                        camera_id=spec.camera_id,
                        initial_graph=compiled,
                        stream_pool=self._stream_pool,
                        result_bus=self._result_bus,
                    )
                    self._runners[spec.camera_id] = runner
                    self._watchdog.register(spec.camera_id, spec.lease_id, spec.lease_ttl_seconds)
        except Exception:
            compiled.teardown_logic()
            self._operator_pool.release_refs(compiled.operator_version_ids)
            raise

        # Step 5 & 6: Tear down old logic instances and release old operator references.
        if old_graph is not None:
            old_graph.teardown_logic()
            self._operator_pool.release_refs(old_graph.operator_version_ids)

    def remove_pipeline(self, camera_id: str, reason: str = "") -> None:
        self._watchdog.remove(camera_id)
        with self._lock:
            runner = self._runners.pop(camera_id, None)
        if runner is None:
            return
        old_graph = runner.stop()
        self._stream_pool.release(camera_id)
        self._result_bus.clear_camera(camera_id)
        old_graph.teardown_logic()
        self._operator_pool.release_refs(old_graph.operator_version_ids)

    def renew_lease(
        self,
        camera_id: str,
        lease_id: str,
        lease_ttl_seconds: int,
        refreshed_stream_url: str = "",
    ) -> bool:
        ok = self._watchdog.renew(camera_id, lease_id, lease_ttl_seconds)
        if ok and refreshed_stream_url:
            self._stream_pool.refresh_url(camera_id, refreshed_stream_url)
        return ok

    def expire_lease_now_for_test(self, camera_id: str) -> None:
        self._watchdog.expire_now(camera_id)

    def active_count(self) -> int:
        with self._lock:
            return len(self._runners)

    def list_pipelines(self) -> list[PipelineStatusSnapshot]:
        with self._lock:
            runners = list(self._runners.values())
        out: list[PipelineStatusSnapshot] = []
        for r in runners:
            g = r.active_graph
            out.append(
                PipelineStatusSnapshot(
                    task_id=g.spec.task_id,
                    camera_id=g.spec.camera_id,
                    config_version=g.spec.config_version,
                    actual_state="running",
                    error_message=r.last_error,
                )
            )
        return out

    def stop_all(self) -> None:
        self._watchdog.stop()
        with self._lock:
            cam_ids = list(self._runners.keys())
        for cam_id in cam_ids:
            self.remove_pipeline(cam_id, reason="shutdown")
