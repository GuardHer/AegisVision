"""算子实例池（OperatorPool）：命名空间隔离热加载、节点级共享单例、显存统计与引用计数安全卸载。"""

from __future__ import annotations

import gc
import importlib
import importlib.util
import re
import sys
import threading
import types
from dataclasses import dataclass, field
from pathlib import Path
from typing import Iterable

from aegis_runtime.contract.manifest import (
    OperatorManifest,
    resolve_entrypoint_file,
    validate_operator_dir,
)
from aegis_runtime.contract.models import OperatorLoadContext
from aegis_runtime.contract.operator import BaseAIOperator, BaseLogicOperator
from aegis_runtime.core.gpu_monitor import sample_used_vram_mb


def _sanitize_ns(version_id: str) -> str:
    return "aegis_op_" + re.sub(r"[^a-zA-Z0-9_]", "_", version_id)


@dataclass
class LoadedOperatorEntry:
    operator_version_id: str
    manifest: OperatorManifest
    package_dir: Path
    namespace: str
    ai_instance: BaseAIOperator | None = None
    logic_cls: type[BaseLogicOperator] | None = None
    lock: threading.Lock = field(default_factory=threading.Lock)
    ref_count: int = 0
    actual_vram_mb: int = 0
    state: str = "loaded"
    error_message: str = ""


class OperatorPool:
    """统一常驻 Runtime 内的算子实例与引用计数管理池。"""

    def __init__(self, work_root: Path, device: str = "cpu") -> None:
        self._work_root = Path(work_root)
        self._work_root.mkdir(parents=True, exist_ok=True)
        self._device = device
        self._lock = threading.RLock()
        self._entries: dict[str, LoadedOperatorEntry] = {}

    def _purge_namespace(self, namespace: str) -> None:
        prefix = namespace + "."
        to_remove = [k for k in list(sys.modules) if k == namespace or k.startswith(prefix)]
        for k in to_remove:
            sys.modules.pop(k, None)

    def _import_entrypoint(self, namespace: str, package_dir: Path, entrypoint: str):
        mod_rel, cls_name = entrypoint.split(":", 1)
        root_pkg = types.ModuleType(namespace)
        root_pkg.__path__ = [str(package_dir)]  # type: ignore[attr-defined]
        root_pkg.__package__ = namespace
        root_pkg.__file__ = str(package_dir / "__init__.py")
        sys.modules[namespace] = root_pkg

        # Ensure intermediate subpackages are registered under the isolated namespace.
        parts = mod_rel.split(".")
        cur_ns = namespace
        cur_dir = package_dir
        for part in parts[:-1]:
            cur_ns = f"{cur_ns}.{part}"
            cur_dir = cur_dir / part
            if cur_ns not in sys.modules:
                sub_pkg = types.ModuleType(cur_ns)
                sub_pkg.__path__ = [str(cur_dir)]  # type: ignore[attr-defined]
                sub_pkg.__package__ = cur_ns
                sub_pkg.__file__ = str(cur_dir / "__init__.py")
                sys.modules[cur_ns] = sub_pkg

        full_mod_name = f"{namespace}.{mod_rel}"
        entry_file = resolve_entrypoint_file(package_dir, entrypoint)
        if entry_file is None:
            raise ImportError(f"entrypoint module for {entrypoint!r} not found in {package_dir}")
        spec = importlib.util.spec_from_file_location(
            full_mod_name,
            entry_file,
            submodule_search_locations=None,
        )
        if spec is None or spec.loader is None:
            raise ImportError(f"cannot create import spec for {entry_file}")
        module = importlib.util.module_from_spec(spec)
        module.__package__ = full_mod_name.rpartition(".")[0]
        sys.modules[full_mod_name] = module
        spec.loader.exec_module(module)
        cls = getattr(module, cls_name, None)
        if cls is None:
            raise ImportError(f"entrypoint class {cls_name!r} not found in {entry_file}")
        return cls

    def load_operator(self, operator_version_id: str, package_dir: Path) -> LoadedOperatorEntry:
        pkg_dir = Path(package_dir).resolve()
        manifest = validate_operator_dir(pkg_dir)

        with self._lock:
            existing = self._entries.get(operator_version_id)
            if existing is not None and existing.state == "loaded":
                return existing

        namespace = _sanitize_ns(operator_version_id)
        before_vram = sample_used_vram_mb(self._device)
        try:
            op_cls = self._import_entrypoint(namespace, pkg_dir, manifest.entrypoint)
            ai_instance: BaseAIOperator | None = None
            logic_cls: type[BaseLogicOperator] | None = None

            if manifest.role in {"base_ai", "task_ai"}:
                if not (isinstance(op_cls, type) and issubclass(op_cls, BaseAIOperator)):
                    raise TypeError(
                        f"{manifest.entrypoint} must subclass BaseAIOperator for role={manifest.role}"
                    )
                work_dir = self._work_root / operator_version_id
                work_dir.mkdir(parents=True, exist_ok=True)
                load_ctx = OperatorLoadContext(
                    operator_version_id=operator_version_id,
                    package_dir=pkg_dir,
                    work_dir=work_dir,
                    device=self._device,
                    default_params=manifest.default_params(),
                )
                ai_instance = op_cls()
                ai_instance.load(load_ctx)
            else:
                if not (isinstance(op_cls, type) and issubclass(op_cls, BaseLogicOperator)):
                    raise TypeError(
                        f"{manifest.entrypoint} must subclass BaseLogicOperator for role=logic"
                    )
                logic_cls = op_cls
        except Exception:
            self._purge_namespace(namespace)
            raise

        after_vram = sample_used_vram_mb(self._device)
        actual_vram = max(0, after_vram - before_vram)
        if actual_vram == 0 and self._device.startswith("cuda"):
            actual_vram = manifest.resources.base_vram_mb

        entry = LoadedOperatorEntry(
            operator_version_id=operator_version_id,
            manifest=manifest,
            package_dir=pkg_dir,
            namespace=namespace,
            ai_instance=ai_instance,
            logic_cls=logic_cls,
            actual_vram_mb=actual_vram,
            state="loaded",
        )
        with self._lock:
            self._entries[operator_version_id] = entry
        return entry

    def get(self, operator_version_id: str) -> LoadedOperatorEntry:
        with self._lock:
            entry = self._entries.get(operator_version_id)
            if entry is None:
                raise KeyError(f"operator version not loaded: {operator_version_id}")
            return entry

    def list_operators(self) -> list[LoadedOperatorEntry]:
        with self._lock:
            return list(self._entries.values())

    def acquire_refs(self, operator_version_ids: Iterable[str]) -> None:
        unique_ids = sorted(set(operator_version_ids))
        with self._lock:
            for vid in unique_ids:
                entry = self._entries.get(vid)
                if entry is None or entry.state != "loaded":
                    raise KeyError(f"operator version not ready: {vid}")
            for vid in unique_ids:
                self._entries[vid].ref_count += 1

    def release_refs(self, operator_version_ids: Iterable[str]) -> None:
        unique_ids = sorted(set(operator_version_ids))
        with self._lock:
            for vid in unique_ids:
                entry = self._entries.get(vid)
                if entry is not None and entry.ref_count > 0:
                    entry.ref_count -= 1

    def unload_operator(self, operator_version_id: str) -> None:
        with self._lock:
            entry = self._entries.get(operator_version_id)
            if entry is None:
                return
            if entry.ref_count > 0:
                raise RuntimeError(
                    f"operator {operator_version_id} is currently in use by {entry.ref_count} pipeline(s)"
                )
            entry.state = "unloading"
            self._entries.pop(operator_version_id, None)

        if entry.ai_instance is not None:
            try:
                entry.ai_instance.unload()
            finally:
                entry.ai_instance = None
        entry.logic_cls = None
        self._purge_namespace(entry.namespace)
        gc.collect()
        if self._device.startswith("cuda"):
            try:
                import torch  # type: ignore[import-not-found]

                if torch.cuda.is_available():
                    torch.cuda.empty_cache()
            except Exception:
                pass

    def unload_all(self) -> None:
        with self._lock:
            ids = list(self._entries.keys())
            for vid in ids:
                self._entries[vid].ref_count = 0
        for vid in ids:
            self.unload_operator(vid)
