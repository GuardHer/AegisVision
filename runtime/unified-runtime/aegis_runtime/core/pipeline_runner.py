"""单摄像头 DAG 执行器（CameraDAGRunner）：FrameContext 共享、分支过滤/节流与不断流热切换。"""

from __future__ import annotations

import logging
import threading
import time
from typing import Any

from aegis_runtime.contract.models import Detection, FrameContext, ROI
from aegis_runtime.core.dag_compiler import CompiledDAG, CompiledNode
from aegis_runtime.core.result_bus import EmittedFrameResult, ResultBus
from aegis_runtime.core.stream_pool import StreamPool

logger = logging.getLogger(__name__)


def _filter_detections(
    dets: list[Detection],
    filter_labels: tuple[str, ...],
    min_confidence: float,
    rois: tuple[ROI, ...],
) -> list[Detection]:
    out: list[Detection] = []
    for d in dets:
        if filter_labels and d.label not in filter_labels:
            continue
        if min_confidence > 0 and d.confidence < min_confidence:
            continue
        if rois:
            pt = d.bottom_center()
            if not any(r.contains_point(pt.x, pt.y) for r in rois):
                continue
        out.append(d)
    return out


class CameraDAGRunner:
    """每路摄像头独立的 DAG 调度执行线程，支持微秒级原子热替换 DAG 而不中断拉流。"""

    def __init__(
        self,
        camera_id: str,
        initial_graph: CompiledDAG,
        stream_pool: StreamPool,
        result_bus: ResultBus,
    ) -> None:
        self.camera_id = camera_id
        self._stream_pool = stream_pool
        self._result_bus = result_bus
        self._graph_lock = threading.Lock()
        self._exec_lock = threading.Lock()
        self._active_graph: CompiledDAG = initial_graph
        self._last_node_exec: dict[str, float] = {}
        self._last_frame_idx: int = -1
        self._last_error: str = ""
        self._stop = threading.Event()
        self._thread = threading.Thread(
            target=self._run, name=f"dag-{camera_id[:8]}", daemon=True
        )
        self._thread.start()

    @property
    def active_graph(self) -> CompiledDAG:
        with self._graph_lock:
            return self._active_graph

    @property
    def last_error(self) -> str:
        return self._last_error

    def swap_graph(self, new_graph: CompiledDAG) -> CompiledDAG:
        """原子替换当前执行图并等待在途帧执行完毕，再返回旧图供安全清理与释放引用。"""
        with self._exec_lock:
            with self._graph_lock:
                old = self._active_graph
                self._active_graph = new_graph
                self._last_node_exec.clear()
                return old

    def stop(self) -> CompiledDAG:
        self._stop.set()
        self._thread.join(timeout=2.5)
        with self._graph_lock:
            return self._active_graph

    def _run(self) -> None:
        while not self._stop.is_set():
            graph = self.active_graph
            fps = max(1, int(graph.spec.target_fps or 5))
            interval = 1.0 / fps
            t0 = time.monotonic()

            frame = self._stream_pool.read_latest(self.camera_id)
            if frame is None or frame.frame_index == self._last_frame_idx:
                self._stop.wait(min(0.02, interval))
                continue
            self._last_frame_idx = frame.frame_index

            try:
                with self._exec_lock:
                    exec_graph = self.active_graph
                    self._execute_frame(exec_graph, frame, t0)
            except Exception as exc:  # noqa: BLE001
                self._last_error = str(exc)
                logger.warning("pipeline frame error camera=%s: %s", self.camera_id, exc)

            elapsed = time.monotonic() - t0
            remain = interval - elapsed
            if remain > 0:
                self._stop.wait(remain)

    def _execute_frame(self, graph: CompiledDAG, frame, now_mono: float) -> None:
        ctx = FrameContext(camera_id=self.camera_id, task_id=graph.spec.task_id, frame=frame)
        skipped_nodes: set[str] = set()
        emitted_detections: list[Detection] = []

        for cn in graph.ordered_nodes:
            nid = cn.spec.node_id

            # Skip branch if any required upstream node was skipped or errored on this frame.
            upstream_skipped = any(
                e.from_node_id != "__source__" and e.from_node_id in skipped_nodes
                for e in cn.incoming_edges
            )
            if upstream_skipped:
                skipped_nodes.add(nid)
                continue

            # Branch-level independent FPS throttling (e.g., smoking at 2 FPS on a 5 FPS shared upstream).
            if cn.spec.max_fps > 0:
                last_t = self._last_node_exec.get(nid, 0.0)
                if last_t > 0 and (now_mono - last_t) < (1.0 / cn.spec.max_fps):
                    skipped_nodes.add(nid)
                    continue
                self._last_node_exec[nid] = now_mono

            inputs = self._assemble_inputs(ctx, cn)
            node_t0 = time.monotonic()
            try:
                if cn.entry.ai_instance is not None:
                    op = cn.entry.ai_instance
                    if op.thread_safe:
                        out = op.infer(ctx, inputs, cn.node_cfg)
                    else:
                        with cn.entry.lock:
                            out = op.infer(ctx, inputs, cn.node_cfg)
                elif cn.logic_instance is not None:
                    out = cn.logic_instance.process(ctx, inputs)
                else:
                    out = {}
            except Exception as exc:  # noqa: BLE001
                self._last_error = f"{nid}: {exc}"
                logger.warning("node error camera=%s node=%s: %s", self.camera_id, nid, exc)
                skipped_nodes.add(nid)
                continue

            ctx.timings_ms[nid] = (time.monotonic() - node_t0) * 1000.0
            if isinstance(out, dict):
                ctx.set_output(nid, out)
                if cn.spec.emit_output:
                    dets = out.get("detections")
                    if isinstance(dets, list):
                        for d in dets:
                            if isinstance(d, Detection):
                                emitted_detections.append(
                                    Detection(
                                        bbox=d.clamped_bbox(),
                                        label=d.label,
                                        confidence=d.confidence,
                                        track_id=d.track_id,
                                        is_abnormal=d.is_abnormal,
                                        attributes=dict(d.attributes),
                                        pipeline_node_id=nid,
                                        operator_version_id=cn.spec.operator_version_id,
                                    )
                                )

        if emitted_detections:
            has_abnormal = any(d.is_abnormal for d in emitted_detections)
            snapshot = frame.encode_jpeg(85) if has_abnormal else b""
            self._result_bus.publish(
                EmittedFrameResult(
                    task_id=graph.spec.task_id,
                    camera_id=self.camera_id,
                    timestamp_ms=frame.timestamp_ms,
                    frame_width=frame.width,
                    frame_height=frame.height,
                    is_heartbeat=False,
                    detections=emitted_detections,
                    snapshot_jpeg=snapshot,
                    config_version=graph.spec.config_version,
                )
            )
        else:
            self._result_bus.publish(
                EmittedFrameResult(
                    task_id=graph.spec.task_id,
                    camera_id=self.camera_id,
                    timestamp_ms=frame.timestamp_ms,
                    frame_width=frame.width,
                    frame_height=frame.height,
                    is_heartbeat=True,
                    detections=[],
                    snapshot_jpeg=b"",
                    config_version=graph.spec.config_version,
                )
            )

    def _assemble_inputs(self, ctx: FrameContext, cn: CompiledNode) -> dict[str, Any]:
        inputs: dict[str, Any] = {"frame": ctx.frame}
        for edge in cn.incoming_edges:
            if edge.from_node_id == "__source__":
                inputs[edge.to_port] = ctx.frame
                continue
            val = ctx.get_output(edge.from_node_id, edge.from_port)
            if isinstance(val, list) and (not val or isinstance(val[0], Detection)):
                filtered = _filter_detections(
                    val,
                    filter_labels=edge.filter_labels,
                    min_confidence=cn.node_cfg.min_confidence,
                    rois=cn.node_cfg.rois,
                )
                prev = inputs.get(edge.to_port)
                if isinstance(prev, list):
                    inputs[edge.to_port] = prev + filtered
                else:
                    inputs[edge.to_port] = filtered
            else:
                inputs[edge.to_port] = val
        return inputs
