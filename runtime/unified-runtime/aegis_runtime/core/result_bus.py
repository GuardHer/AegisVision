"""有界结果分发总线（ResultBus）：慢消费丢旧保新 + 无目标空帧 1s 心跳节流。"""

from __future__ import annotations

import queue
import threading
import time
from dataclasses import dataclass, field

from aegis_runtime.contract.models import Detection


@dataclass
class EmittedFrameResult:
    task_id: str
    camera_id: str
    timestamp_ms: int
    frame_width: int
    frame_height: int
    is_heartbeat: bool
    detections: list[Detection] = field(default_factory=list)
    snapshot_jpeg: bytes = b""
    config_version: int = 1


class ResultBus:
    def __init__(self, max_queue_size: int = 256, heartbeat_interval_s: float = 1.0) -> None:
        self._queue: queue.Queue[EmittedFrameResult] = queue.Queue(maxsize=max(8, max_queue_size))
        self._heartbeat_interval_s = max(0.05, float(heartbeat_interval_s))
        self._lock = threading.Lock()
        self._last_sent: dict[str, float] = {}
        self._closed = False

    def publish(self, result: EmittedFrameResult) -> bool:
        if self._closed:
            return False
        now = time.monotonic()
        if result.is_heartbeat:
            with self._lock:
                prev = self._last_sent.get(result.camera_id, 0.0)
                if now - prev < self._heartbeat_interval_s:
                    return False
                self._last_sent[result.camera_id] = now
        else:
            with self._lock:
                self._last_sent[result.camera_id] = now

        try:
            self._queue.put_nowait(result)
            return True
        except queue.Full:
            # Drop oldest to keep live frames low-latency.
            try:
                self._queue.get_nowait()
            except queue.Empty:
                pass
            try:
                self._queue.put_nowait(result)
                return True
            except queue.Full:
                return False

    def pop(self, timeout: float = 0.2) -> EmittedFrameResult | None:
        try:
            return self._queue.get(timeout=timeout)
        except queue.Empty:
            return None

    def clear_camera(self, camera_id: str) -> None:
        with self._lock:
            self._last_sent.pop(camera_id, None)

    def close(self) -> None:
        self._closed = True
