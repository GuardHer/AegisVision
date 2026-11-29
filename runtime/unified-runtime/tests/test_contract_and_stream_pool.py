from __future__ import annotations

import threading
import time

from aegis_runtime.contract.models import (
    Detection,
    Frame,
    FrameContext,
    NodeConfig,
    Point,
    ROI,
)
from aegis_runtime.core.stream_pool import FrameSource, StreamPool


class FakeImage:
    """Simple 2D grid stand-in so tests work with or without numpy/cv2."""

    def __init__(self, width: int, height: int) -> None:
        self.width = width
        self.height = height
        self.shape = (height, width, 3)

    def __getitem__(self, item):
        ys, xs = item[0], item[1]
        h = max(0, (ys.stop or self.height) - (ys.start or 0))
        w = max(0, (xs.stop or self.width) - (xs.start or 0))
        return FakeImage(w, h)


class FakeFrameSource(FrameSource):
    def __init__(self, frames: list[Frame | None]) -> None:
        self._frames = list(frames)
        self._idx = 0
        self.opened_urls: list[str] = []
        self.closed = False

    def open(self, stream_url: str, protocol: str = "rtsp") -> None:
        self.opened_urls.append(stream_url)

    def read(self) -> Frame | None:
        if self._idx < len(self._frames):
            f = self._frames[self._idx]
            self._idx += 1
            return f
        return self._frames[-1] if self._frames else None

    def close(self) -> None:
        self.closed = True


def test_frame_crop_bbox_and_cached_jpeg() -> None:
    calls = 0

    def encoder(img, quality: int) -> bytes:
        nonlocal calls
        calls += 1
        return f"jpeg-{quality}".encode("utf-8")

    frame = Frame(
        image=FakeImage(1000, 500),
        width=1000,
        height=500,
        timestamp_ms=1700000000000,
        frame_index=1,
        _jpeg_encoder=encoder,
    )
    cropped = frame.crop_bbox((0.1, 0.2, 0.5, 0.8))
    assert cropped.width == 400
    assert cropped.height == 300

    # JPEG encoding must be cached per Frame (encoded only once even when called twice)
    assert frame.encode_jpeg(85) == b"jpeg-85"
    assert frame.encode_jpeg(85) == b"jpeg-85"
    assert calls == 1

    # Detection pixel helper + ROI point check
    det = Detection.from_xyxy_pixels(100, 100, 300, 400, 1000, 500, label="person", confidence=0.9)
    assert det.bbox == (0.1, 0.2, 0.3, 0.8)
    roi = ROI(
        roi_id="roi-1",
        name="Station 1",
        roi_type="polygon",
        points=[Point(0.0, 0.0), Point(0.5, 0.0), Point(0.5, 1.0), Point(0.0, 1.0)],
    )
    assert roi.contains_point(det.bottom_center().x, det.bottom_center().y)

    ctx = FrameContext(camera_id="cam-1", task_id="task-1", frame=frame)
    ctx.set_output("n_person", {"detections": [det]})
    assert ctx.get_output("n_person", "detections") == [det]

    cfg = NodeConfig(camera_id="cam-1", node_id="n_helmet", params={"head_crop_ratio": 0.4})
    assert cfg.get_param("head_crop_ratio", 0.35) == 0.4
    assert cfg.get_param("missing", 0.5) == 0.5


def test_stream_pool_single_decoder_latest_frame_and_url_refresh() -> None:
    created: list[FakeFrameSource] = []

    def factory(url: str, protocol: str) -> FrameSource:
        src = FakeFrameSource(
            [
                Frame(image=None, width=640, height=360, timestamp_ms=1, frame_index=1),
                Frame(image=None, width=640, height=360, timestamp_ms=2, frame_index=2),
            ]
        )
        created.append(src)
        return src

    pool = StreamPool(source_factory=factory, poll_interval_s=0.005)
    try:
        pool.acquire("cam-1", "rtsp://host/cam1?token=1")
        # Re-acquiring same camera_id with same URL must reuse existing decoder
        pool.acquire("cam-1", "rtsp://host/cam1?token=1")
        assert len(created) == 1
        assert pool.active_count() == 1

        deadline = time.monotonic() + 1.0
        latest = None
        while time.monotonic() < deadline:
            latest = pool.read_latest("cam-1")
            if latest is not None and latest.frame_index >= 2:
                break
            time.sleep(0.01)
        assert latest is not None and latest.frame_index == 2

        # Refreshing with identical URL must not reopen
        pool.refresh_url("cam-1", "rtsp://host/cam1?token=1")
        assert created[0].opened_urls == ["rtsp://host/cam1?token=1"]

        # Refreshing with new token URL triggers seamless reopen
        pool.refresh_url("cam-1", "rtsp://host/cam1?token=2")
        deadline = time.monotonic() + 1.0
        while time.monotonic() < deadline and len(created[0].opened_urls) < 2:
            time.sleep(0.01)
        assert created[0].opened_urls[-1] == "rtsp://host/cam1?token=2"
    finally:
        pool.release_all()
    assert created[0].closed
    assert pool.active_count() == 0


def test_stream_pool_returns_none_while_reconnecting() -> None:
    def factory(url: str, protocol: str) -> FrameSource:
        return FakeFrameSource([None])

    pool = StreamPool(source_factory=factory, poll_interval_s=0.005)
    try:
        pool.acquire("cam-offline", "rtsp://host/offline")
        time.sleep(0.03)
        assert pool.read_latest("cam-offline") is None
    finally:
        pool.release_all()


def test_stream_pool_reconnects_after_mid_stream_drop() -> None:
    opens = 0
    read_calls = 0

    class FlakySource(FrameSource):
        def open(self, stream_url: str, protocol: str = "rtsp") -> None:
            nonlocal opens
            opens += 1

        def read(self) -> Frame | None:
            nonlocal read_calls
            read_calls += 1
            if read_calls == 2:
                return None  # simulate RTSP mid-stream drop
            return Frame(image=None, width=640, height=360, timestamp_ms=read_calls, frame_index=read_calls)

        def close(self) -> None:
            pass

    pool = StreamPool(source_factory=lambda u, p: FlakySource(), poll_interval_s=0.005)
    try:
        pool.acquire("cam-flaky", "rtsp://host/flaky")
        deadline = time.monotonic() + 1.5
        while time.monotonic() < deadline and opens < 2:
            time.sleep(0.01)
        assert opens >= 2, f"expected stream reconnect (opens >= 2), got {opens}"
        deadline2 = time.monotonic() + 1.0
        latest = None
        while time.monotonic() < deadline2:
            latest = pool.read_latest("cam-flaky")
            if latest is not None and latest.frame_index >= 3:
                break
            time.sleep(0.01)
        assert latest is not None and latest.frame_index >= 3
    finally:
        pool.release("cam-flaky")
