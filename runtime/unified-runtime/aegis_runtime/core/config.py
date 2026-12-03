"""Runtime 启动配置（由环境变量或构造参数加载）。"""

from __future__ import annotations

import os
from dataclasses import dataclass
from pathlib import Path

from aegis_runtime import __version__ as _PKG_VERSION


@dataclass(frozen=True)
class RuntimeConfig:
    listen_addr: str = "127.0.0.1:50051"
    device: str = "cpu"
    work_dir: Path = Path("./.aegis_runtime_work")
    max_video_streams: int = 16
    heartbeat_interval_s: float = 1.0
    lease_scan_interval_s: float = 2.0
    result_queue_size: int = 256
    runtime_version: str = _PKG_VERSION
    runtime_api_version: str = "1.0"
    max_workers: int = 16

    @classmethod
    def from_env(cls) -> RuntimeConfig:
        return cls(
            listen_addr=os.getenv("AEGIS_RUNTIME_ADDR", "127.0.0.1:50051"),
            device=os.getenv("AEGIS_RUNTIME_DEVICE", "cpu"),
            work_dir=Path(os.getenv("AEGIS_RUNTIME_WORK_DIR", "./.aegis_runtime_work")),
            max_video_streams=int(os.getenv("AEGIS_MAX_VIDEO_STREAMS", "16")),
            heartbeat_interval_s=float(os.getenv("AEGIS_HEARTBEAT_INTERVAL_S", "1.0")),
            lease_scan_interval_s=float(os.getenv("AEGIS_LEASE_SCAN_INTERVAL_S", "2.0")),
            result_queue_size=int(os.getenv("AEGIS_RESULT_QUEUE_SIZE", "256")),
            runtime_version=os.getenv("AEGIS_RUNTIME_VERSION", _PKG_VERSION),
        )
