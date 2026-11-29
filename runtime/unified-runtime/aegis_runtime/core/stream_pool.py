"""单摄像头唯一拉流解码池（StreamPool）。

设计要点：
1. 每路摄像头（``camera_id``）仅维护 1 条后台拉流线程和容量为 1 的最新帧槽位，
   新帧直接覆盖旧帧，彻底避免积压高延迟。
2. 摄像头 DAG 热更新时只要 ``stream_url`` 不变，解码器不断流、不重连。
3. ``RenewLease`` 刷新短期 RTSP Token 时调用 :meth:`StreamPool.refresh_url` 平滑切流。
4. 断流重连期间 :meth:`StreamPool.read_latest` 返回 ``None``，确保平台侧离岗检测自动停表。
"""

from __future__ import annotations

import logging
import os
import threading
import time
from abc import ABC, abstractmethod
from typing import Callable

from aegis_runtime.contract.models import Frame

logger = logging.getLogger(__name__)


class FrameSource(ABC):
    """底层视频帧拉取源抽象（默认 OpenCV RTSP，可在单测中注入 FakeFrameSource）。"""

    @abstractmethod
    def open(self, stream_url: str, protocol: str = "rtsp") -> None: ...

    @abstractmethod
    def read(self) -> Frame | None: ...

    @abstractmethod
    def close(self) -> None: ...


class OpenCVStreamSource(FrameSource):
    """基于 OpenCV FFmpeg 后端的低延迟 RTSP over TCP 拉流源。"""

    def __init__(self) -> None:
        self._cap = None
        self._frame_index = 0

    def open(self, stream_url: str, protocol: str = "rtsp") -> None:
        self.close()
        if not stream_url:
            return
        os.environ.setdefault("OPENCV_FFMPEG_CAPTURE_OPTIONS", "rtsp_transport;tcp")
        import cv2  # type: ignore[import-not-found]

        cap = cv2.VideoCapture(stream_url, cv2.CAP_FFMPEG)
        if not cap.isOpened():
            cap.release()
            raise RuntimeError(f"failed to open stream source: {stream_url}")
        if hasattr(cv2, "CAP_PROP_BUFFERSIZE"):
            cap.set(cv2.CAP_PROP_BUFFERSIZE, 1)
        self._cap = cap

    def read(self) -> Frame | None:
        if self._cap is None or not self._cap.isOpened():
            return None
        ok, img = self._cap.read()
        if not ok or img is None:
            return None
        self._frame_index += 1
        h, w = img.shape[:2]
        return Frame(
            image=img,
            width=int(w),
            height=int(h),
            timestamp_ms=int(time.time() * 1000),
            frame_index=self._frame_index,
        )

    def close(self) -> None:
        if self._cap is not None:
            try:
                self._cap.release()
            except Exception:
                pass
            self._cap = None


class _StreamSlot:
    def __init__(
        self,
        camera_id: str,
        stream_url: str,
        protocol: str,
        source: FrameSource,
        poll_interval_s: float,
    ) -> None:
        self.camera_id = camera_id
        self.protocol = protocol
        self._source = source
        self._poll_interval_s = max(0.001, poll_interval_s)
        self._lock = threading.Lock()
        self._url = stream_url
        self._pending_url: str | None = stream_url
        self._latest_frame: Frame | None = None
        self._stop = threading.Event()
        self._thread = threading.Thread(
            target=self._run, name=f"stream-{camera_id[:8]}", daemon=True
        )
        self._thread.start()

    def refresh_url(self, new_url: str) -> None:
        if not new_url:
            return
        with self._lock:
            if new_url == self._url:
                return
            self._url = new_url
            self._pending_url = new_url

    def read_latest(self) -> Frame | None:
        with self._lock:
            return self._latest_frame

    def stop(self) -> None:
        self._stop.set()
        self._thread.join(timeout=2.0)
        try:
            self._source.close()
        except Exception:
            pass

    def _run(self) -> None:
        base_backoff = max(0.05, min(0.5, self._poll_interval_s * 5))
        backoff_s = base_backoff
        opened = False
        while not self._stop.is_set():
            with self._lock:
                next_url = self._pending_url
                self._pending_url = None
            if next_url is not None:
                try:
                    self._source.open(next_url, self.protocol)
                    opened = True
                    backoff_s = base_backoff
                except Exception as exc:  # noqa: BLE001
                    logger.warning("stream open failed camera=%s: %s", self.camera_id, exc)
                    opened = False
                    with self._lock:
                        self._latest_frame = None
                        if self._pending_url is None:
                            self._pending_url = next_url
                    self._stop.wait(backoff_s)
                    backoff_s = min(5.0, backoff_s * 2.0)
                    continue

            if not opened:
                self._stop.wait(self._poll_interval_s)
                continue

            try:
                frame = self._source.read()
            except Exception as exc:  # noqa: BLE001
                logger.warning("stream read error camera=%s: %s", self.camera_id, exc)
                frame = None

            if frame is None:
                try:
                    self._source.close()
                except Exception:
                    pass
                opened = False
                with self._lock:
                    self._latest_frame = None
                    if self._pending_url is None and self._url:
                        self._pending_url = self._url
                self._stop.wait(backoff_s)
                backoff_s = min(5.0, backoff_s * 2.0)
            else:
                backoff_s = base_backoff
                with self._lock:
                    self._latest_frame = frame
                self._stop.wait(self._poll_interval_s)


class StreamPool:
    """节点级单摄像头拉流解码池，保证每路摄像头全机只拉流解码 1 次。"""

    def __init__(
        self,
        source_factory: Callable[[str, str], FrameSource] | None = None,
        poll_interval_s: float = 0.01,
    ) -> None:
        self._source_factory = source_factory or (lambda url, proto: OpenCVStreamSource())
        self._poll_interval_s = poll_interval_s
        self._lock = threading.Lock()
        self._slots: dict[str, _StreamSlot] = {}

    def acquire(self, camera_id: str, stream_url: str, protocol: str = "rtsp") -> None:
        with self._lock:
            existing = self._slots.get(camera_id)
            if existing is not None:
                existing.refresh_url(stream_url)
                return
            src = self._source_factory(stream_url, protocol)
            self._slots[camera_id] = _StreamSlot(
                camera_id=camera_id,
                stream_url=stream_url,
                protocol=protocol,
                source=src,
                poll_interval_s=self._poll_interval_s,
            )

    def refresh_url(self, camera_id: str, new_url: str) -> None:
        with self._lock:
            slot = self._slots.get(camera_id)
        if slot is not None:
            slot.refresh_url(new_url)

    def read_latest(self, camera_id: str) -> Frame | None:
        with self._lock:
            slot = self._slots.get(camera_id)
        return slot.read_latest() if slot is not None else None

    def release(self, camera_id: str) -> None:
        with self._lock:
            slot = self._slots.pop(camera_id, None)
        if slot is not None:
            slot.stop()

    def release_all(self) -> None:
        with self._lock:
            slots = list(self._slots.values())
            self._slots.clear()
        for slot in slots:
            slot.stop()

    def active_count(self) -> int:
        with self._lock:
            return len(self._slots)
