"""租约看门狗（LeaseWatchdog）：超时未续租自动回收摄像头管道释放算子与解码资源。"""

from __future__ import annotations

import threading
import time
from typing import Callable


class LeaseWatchdog:
    def __init__(
        self,
        scan_interval_s: float,
        on_expired: Callable[[str], None],
    ) -> None:
        self._scan_interval_s = max(0.02, float(scan_interval_s))
        self._on_expired = on_expired
        self._lock = threading.Lock()
        self._leases: dict[str, tuple[str, float]] = {}  # camera_id -> (lease_id, deadline_monotonic)
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._run, name="lease-watchdog", daemon=True)
        self._thread.start()

    def register(self, camera_id: str, lease_id: str, ttl_seconds: int) -> None:
        ttl = max(1, int(ttl_seconds or 30))
        with self._lock:
            self._leases[camera_id] = (lease_id, time.monotonic() + ttl)

    def renew(self, camera_id: str, lease_id: str, ttl_seconds: int) -> bool:
        ttl = max(1, int(ttl_seconds or 30))
        with self._lock:
            existing = self._leases.get(camera_id)
            if existing is None:
                return False
            if lease_id and existing[0] and existing[0] != lease_id:
                return False
            self._leases[camera_id] = (lease_id or existing[0], time.monotonic() + ttl)
            return True

    def expire_now(self, camera_id: str) -> None:
        with self._lock:
            existing = self._leases.get(camera_id)
            if existing is not None:
                self._leases[camera_id] = (existing[0], time.monotonic() - 1.0)

    def remove(self, camera_id: str) -> None:
        with self._lock:
            self._leases.pop(camera_id, None)

    def stop(self) -> None:
        self._stop.set()
        self._thread.join(timeout=2.0)

    def _run(self) -> None:
        while not self._stop.wait(self._scan_interval_s):
            now = time.monotonic()
            expired: list[str] = []
            with self._lock:
                for cam_id, (_, deadline) in list(self._leases.items()):
                    if now >= deadline:
                        expired.append(cam_id)
                        self._leases.pop(cam_id, None)
            for cam_id in expired:
                try:
                    self._on_expired(cam_id)
                except Exception:
                    pass
