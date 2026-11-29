"""GPU / 硬件画像与显存采样（无 GPU 环境安全降级为 CPU 画像）。"""

from __future__ import annotations

import platform
from dataclasses import dataclass


@dataclass(frozen=True)
class GPUInfo:
    arch: str
    accelerator: str
    gpu_model: str
    cuda_version: str
    vram_total_mb: int
    vram_free_mb: int


def _normalize_arch() -> str:
    machine = platform.machine().lower()
    if machine in {"x86_64", "amd64"}:
        return "amd64"
    if machine in {"aarch64", "arm64"}:
        return "arm64"
    return machine or "amd64"


def sample_used_vram_mb(device: str = "cpu") -> int:
    if not device.startswith("cuda"):
        return 0
    try:
        import torch  # type: ignore[import-not-found]

        if torch.cuda.is_available():
            return int(torch.cuda.memory_allocated() // (1024 * 1024))
    except Exception:
        pass
    return 0


def sample_hardware_profile(device: str = "cpu") -> GPUInfo:
    arch = _normalize_arch()
    if device.startswith("cuda"):
        try:
            import torch  # type: ignore[import-not-found]

            if torch.cuda.is_available():
                idx = 0
                if ":" in device:
                    idx = int(device.split(":", 1)[1])
                free_b, total_b = torch.cuda.mem_get_info(idx)
                return GPUInfo(
                    arch=arch,
                    accelerator="nvidia_cuda",
                    gpu_model=torch.cuda.get_device_name(idx),
                    cuda_version=str(torch.version.cuda or ""),
                    vram_total_mb=int(total_b // (1024 * 1024)),
                    vram_free_mb=int(free_b // (1024 * 1024)),
                )
        except Exception:
            pass
    return GPUInfo(
        arch=arch,
        accelerator="cpu",
        gpu_model="",
        cuda_version="",
        vram_total_mb=0,
        vram_free_mb=0,
    )
