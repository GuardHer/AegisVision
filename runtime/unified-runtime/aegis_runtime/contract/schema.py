"""Code-First 算子声明契约：用 Python 强类型定义参数与端口，自动生成 operator.yaml。

设计目标：
- 算法工程师只需在 ``op.py`` 中用标准 ``@dataclass``（或 Pydantic ``BaseModel``）定义参数类，
  并用 ``@operator_spec(...)`` 装饰算子类，即可获得完整 IDE 补全与静态类型检查。
- 执行 ``aegis-op gen-manifest <op_dir>``（或 ``aegis-op pack --gen-manifest``）自动导出
  符合平台契约的 ``operator.yaml``，彻底消除 YAML 与代码之间的参数名漂移。
- 100% 向后兼容手写 ``operator.yaml`` 的存量算子。
"""

from __future__ import annotations

import dataclasses
import importlib.util
import sys
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable, Sequence, TypeVar

import yaml

from aegis_runtime.contract.manifest import parse_manifest_dict
from aegis_runtime.contract.operator import BaseAIOperator, BaseLogicOperator

T = TypeVar("T", bound=type[Any])


@dataclass(frozen=True)
class PortDef:
    """强类型端口声明基类。"""

    name: str
    port_type: str
    labels: tuple[str, ...] = ()
    required: bool = True

    def to_manifest_dict(self, *, is_output: bool = False) -> dict[str, Any]:
        out: dict[str, Any] = {
            "name": self.name,
            "type": self.port_type,
        }
        if not is_output and not self.required:
            out["required"] = False
        if self.labels:
            out["labels"] = list(self.labels)
        return out


def ImagePort(name: str = "frame", *, required: bool = True) -> PortDef:
    """声明原始图像输入端口（BGR 帧）。"""
    return PortDef(name=name, port_type="image", required=required)


def DetectionsPort(
    name: str = "detections",
    *,
    labels: Sequence[str] = (),
    required: bool = True,
) -> PortDef:
    """声明目标检测/分割/姿态结果端口。"""
    return PortDef(name=name, port_type="detections", labels=tuple(labels), required=required)


def TracksPort(
    name: str = "tracks",
    *,
    labels: Sequence[str] = (),
    required: bool = True,
) -> PortDef:
    """声明多目标轨迹端口。"""
    return PortDef(name=name, port_type="tracks", labels=tuple(labels), required=required)


def EventsPort(name: str = "events", *, required: bool = True) -> PortDef:
    """声明逻辑事件端口。"""
    return PortDef(name=name, port_type="events", required=required)


def param(
    default: Any,
    *,
    label: str,
    label_en: str = "",
    description: str = "",
    min: float | int | None = None,  # noqa: A002
    max: float | int | None = None,  # noqa: A002
    step: float | int | None = None,
    unit: str = "",
    options: Sequence[dict[str, Any]] | None = None,
    merge_strategy: str = "override",
    group: str = "basic",
) -> Any:
    """为 ``@dataclass`` 参数字段附加前端表单元数据。"""
    meta: dict[str, Any] = {
        "label": label,
    }
    if merge_strategy and merge_strategy != "override":
        meta["merge_strategy"] = merge_strategy
    if group and group != "basic":
        meta["group"] = group
    if label_en:
        meta["label_en"] = label_en
    if description:
        meta["description"] = description
    if min is not None:
        meta["min"] = min
    if max is not None:
        meta["max"] = max
    if step is not None:
        meta["step"] = step
    if unit:
        meta["unit"] = unit
    if options:
        meta["options"] = list(options)
    return field(default=default, metadata={"aegis_param": meta})


@dataclass(frozen=True)
class OperatorSpecMeta:
    operator_key: str
    version: str
    role: str
    name: str
    description: str = ""
    category: str = ""
    arch: str = "amd64"
    accelerator: str = "cpu"
    runtime_api_version: str = "1.0"
    base_vram_mb: int = 0
    per_stream_vram_mb: int = 0
    base_ram_mb: int = 128
    inputs: tuple[PortDef, ...] = ()
    outputs: tuple[PortDef, ...] = ()
    depends_on: tuple[dict[str, str], ...] = ()
    params_model: type[Any] | None = None


def operator_spec(
    *,
    operator_key: str,
    version: str = "1.0.0",
    role: str = "base_ai",
    name: str,
    description: str = "",
    category: str = "",
    arch: str = "any",
    accelerator: str = "any",
    runtime_api_version: str = "1.0",
    base_vram_mb: int = 0,
    per_stream_vram_mb: int = 0,
    base_ram_mb: int = 128,
    inputs: Sequence[PortDef] = (),
    outputs: Sequence[PortDef] = (),
    depends_on: Sequence[dict[str, str]] = (),
    params_model: type[Any] | None = None,
) -> Callable[[T], T]:
    """装饰算子类，以 Code-First 方式声明算子清单与强类型参数模型。"""
    meta = OperatorSpecMeta(
        operator_key=operator_key,
        version=version,
        role=role,
        name=name,
        description=description,
        category=category,
        arch=arch,
        accelerator=accelerator,
        runtime_api_version=runtime_api_version,
        base_vram_mb=base_vram_mb,
        per_stream_vram_mb=per_stream_vram_mb,
        base_ram_mb=base_ram_mb,
        inputs=tuple(inputs),
        outputs=tuple(outputs),
        depends_on=tuple(depends_on),
        params_model=params_model,
    )

    def _decorator(cls: T) -> T:
        setattr(cls, "__aegis_meta__", meta)
        return cls

    return _decorator


def _infer_param_type(py_type: Any, default_val: Any, has_options: bool) -> str:
    if has_options:
        return "select"
    if isinstance(default_val, bool) or py_type is bool or py_type == "bool":
        return "boolean"
    if isinstance(default_val, int) and not isinstance(default_val, bool):
        return "integer"
    if py_type is int or py_type == "int":
        return "integer"
    if isinstance(default_val, float) or py_type is float or py_type == "float":
        return "number"
    return "string"


def _extract_params_schema(params_model: type[Any] | None) -> list[dict[str, Any]]:
    if params_model is None:
        return []

    out: list[dict[str, Any]] = []

    # 1. Standard Python @dataclass
    if dataclasses.is_dataclass(params_model):
        for f in dataclasses.fields(params_model):
            meta = dict(f.metadata.get("aegis_param") or {})
            default_val = None if f.default is dataclasses.MISSING else f.default
            ptype = _infer_param_type(f.type, default_val, bool(meta.get("options")))
            item: dict[str, Any] = {
                "key": f.name,
                "label": meta.get("label") or f.name,
                "type": ptype,
                "default": default_val,
            }
            if meta.get("merge_strategy") and meta["merge_strategy"] != "override":
                item["merge_strategy"] = meta["merge_strategy"]
            for opt_key in ("label_en", "description", "min", "max", "step", "unit", "options", "group"):
                if opt_key in meta:
                    item[opt_key] = meta[opt_key]
            out.append(item)
        return out

    # 2. Optional Pydantic v2 BaseModel support
    model_fields = getattr(params_model, "model_fields", None)
    if isinstance(model_fields, dict):
        for fname, field_info in model_fields.items():
            default_val = None if str(field_info.default) == "PydanticUndefined" else field_info.default
            extra = dict(getattr(field_info, "json_schema_extra", None) or {})
            ptype = _infer_param_type(field_info.annotation, default_val, bool(extra.get("options")))
            item = {
                "key": fname,
                "label": getattr(field_info, "title", None) or extra.get("label") or fname,
                "type": ptype,
                "default": default_val,
            }
            if extra.get("merge_strategy") and extra["merge_strategy"] != "override":
                item["merge_strategy"] = extra["merge_strategy"]
            if getattr(field_info, "description", None):
                item["description"] = field_info.description
            for meta_obj in getattr(field_info, "metadata", ()):
                if hasattr(meta_obj, "ge") and meta_obj.ge is not None:
                    item["min"] = meta_obj.ge
                if hasattr(meta_obj, "le") and meta_obj.le is not None:
                    item["max"] = meta_obj.le
            for opt_key in ("label_en", "min", "max", "step", "unit", "options", "group"):
                if opt_key in extra:
                    item[opt_key] = extra[opt_key]
            out.append(item)
        return out

    raise TypeError(f"params_model {params_model!r} must be a @dataclass or Pydantic BaseModel")


def extract_manifest_dict(op_cls: type[Any], entrypoint: str) -> dict[str, Any]:
    """从 @operator_spec 装饰的算子类反射生成标准 operator.yaml 字典并完成契约校验。"""
    meta: OperatorSpecMeta | None = getattr(op_cls, "__aegis_meta__", None)
    if meta is None:
        raise ValueError(f"{op_cls.__name__} is not decorated with @operator_spec")

    resources: dict[str, int] = {}
    if meta.base_vram_mb:
        resources["base_vram_mb"] = meta.base_vram_mb
    if meta.per_stream_vram_mb:
        resources["per_stream_vram_mb"] = meta.per_stream_vram_mb
    if meta.base_ram_mb:
        resources["base_ram_mb"] = meta.base_ram_mb

    data: dict[str, Any] = {
        "operator_key": meta.operator_key,
        "version": meta.version.lstrip("vV") if meta.version else "1.0.0",
        "role": meta.role,
        "name": meta.name,
    }
    if meta.description:
        data["description"] = meta.description
    if meta.category:
        data["category"] = meta.category
    if meta.arch and meta.arch != "any":
        data["arch"] = meta.arch
    if meta.accelerator and meta.accelerator != "any":
        data["accelerator"] = meta.accelerator
    if meta.runtime_api_version and meta.runtime_api_version != "1.0":
        data["runtime_api_version"] = meta.runtime_api_version
    data["entrypoint"] = entrypoint
    if meta.depends_on:
        data["depends_on"] = list(meta.depends_on)
    if resources:
        data["resources"] = resources
    data["io_spec"] = {
        "inputs": [p.to_manifest_dict(is_output=False) for p in meta.inputs],
        "outputs": [p.to_manifest_dict(is_output=True) for p in meta.outputs],
    }
    params = _extract_params_schema(meta.params_model)
    if params:
        data["params_schema"] = params

    # Validate against canonical manifest parser before returning
    parse_manifest_dict(data)
    return data


def generate_manifest_for_dir(op_dir: Path, *, module_name: str = "op", write: bool = True) -> dict[str, Any]:
    """扫描算子目录中的 ``op.py``，提取 ``@operator_spec`` 并写入 ``operator.yaml``。"""
    op_dir = op_dir.resolve()
    py_path = op_dir / f"{module_name}.py"
    if not py_path.is_file():
        raise FileNotFoundError(f"operator module not found: {py_path}")

    mod_id = f"aegis_gen_manifest_{op_dir.name}_{time.time_ns()}"
    spec = importlib.util.spec_from_file_location(mod_id, py_path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"failed to load module spec: {py_path}")
    mod = importlib.util.module_from_spec(spec)
    sys.modules[mod_id] = mod
    sys.path.insert(0, str(op_dir))
    try:
        spec.loader.exec_module(mod)
    finally:
        sys.modules.pop(mod_id, None)
        if sys.path and sys.path[0] == str(op_dir):
            sys.path.pop(0)

    candidates: list[type[Any]] = []
    for attr in vars(mod).values():
        if (
            isinstance(attr, type)
            and issubclass(attr, (BaseAIOperator, BaseLogicOperator))
            and hasattr(attr, "__aegis_meta__")
        ):
            candidates.append(attr)

    if len(candidates) != 1:
        raise ValueError(
            f"expected exactly 1 @operator_spec class in {py_path}, found {len(candidates)}"
        )

    op_cls = candidates[0]
    manifest_dict = extract_manifest_dict(op_cls, f"{module_name}:{op_cls.__name__}")
    if write:
        yaml_text = yaml.safe_dump(manifest_dict, allow_unicode=True, sort_keys=False)
        (op_dir / "operator.yaml").write_text(yaml_text, encoding="utf-8")
    return manifest_dict
