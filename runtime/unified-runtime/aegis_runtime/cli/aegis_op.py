"""aegis-op CLI: scaffold, validate, run, and pack AegisVision operator packages."""

from __future__ import annotations

import argparse
import importlib.util
import json
import re
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

from aegis_runtime.contract.manifest import (
    ALLOWED_ROLES,
    OperatorManifest,
    pack_operator,
    resolve_entrypoint_file,
    validate_archive,
    validate_operator_dir,
)
from aegis_runtime.contract.models import (
    Detection,
    Frame,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)
from aegis_runtime.contract.operator import BaseAIOperator, BaseLogicOperator
from aegis_runtime.contract.schema import generate_manifest_for_dir

_OP_KEY_RE = re.compile(r"^[a-z][a-z0-9_]{1,63}$")


def _to_class_name(operator_key: str) -> str:
    return "".join(part.capitalize() for part in operator_key.split("_") if part) + "Operator"


def _render_scaffold(operator_key: str, role: str, name: str, version: str) -> tuple[str, str, str]:
    cls_name = _to_class_name(operator_key)

    if role == "base_ai":
        yaml_text = f"""\
schema_version: "1.0"
operator_key: "{operator_key}"
version: "{version}"
role: "base_ai"
name: "{name}"
description: "基础检测算法算子（由 aegis-op init 生成）"
arch: "amd64"
accelerator: "cpu"
runtime_api_version: "1.0"
entrypoint: "op:{cls_name}"
resources:
  base_vram_mb: 256
  per_stream_vram_mb: 16
  base_ram_mb: 256
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["target"]
params_schema:
  - key: "conf_threshold"
    label: "检测灵敏度"
    label_en: "Confidence Threshold"
    description: "数值越低越灵敏，建议 0.35~0.75"
    type: "number"
    default: 0.45
    min: 0.1
    max: 0.95
    step: 0.05
    merge_strategy: "min"
"""
        op_py = f'''"""基础检测算子：{name}（{operator_key}）。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class {cls_name}(BaseAIOperator):
    """节点级共享权重的基础检测算子。"""

    def __init__(self) -> None:
        self._session: Any = None
        self._device: str = "cpu"

    def load(self, load_ctx: OperatorLoadContext) -> None:
        self._device = load_ctx.device
        # TODO: 从 load_ctx.package_dir / "weights" 加载 ONNX / TensorRT 模型

    def infer(
        self,
        ctx: FrameContext,
        inputs: dict[str, Any],
        node_cfg: NodeConfig,
    ) -> dict[str, Any]:
        conf_threshold = float(node_cfg.get_param("conf_threshold", 0.45))
        frame = inputs.get("frame", ctx.frame)

        # TODO: 替换为真实模型推理；所有 bbox 必须为 [0.0, 1.0] 归一化坐标
        if frame.image is None:
            det = Detection(
                bbox=(0.20, 0.20, 0.45, 0.80),
                label="target",
                confidence=max(conf_threshold, 0.85),
                track_id="t-1",
            )
            return {{"detections": [det]}}

        return {{"detections": []}}

    def unload(self) -> None:
        self._session = None
'''
        test_py = f'''from __future__ import annotations

from pathlib import Path

from aegis_runtime.contract import Frame, FrameContext, NodeConfig, OperatorLoadContext, validate_operator_dir
from op import {cls_name}


def test_{operator_key}_smoke(tmp_path: Path) -> None:
    op_dir = Path(__file__).resolve().parents[1]
    manifest = validate_operator_dir(op_dir)

    op = {cls_name}()
    op.load(OperatorLoadContext("ver-1", op_dir, tmp_path, "cpu", manifest.default_params()))
    frame = Frame(image=None, width=1280, height=720, timestamp_ms=1700000000000, frame_index=1)
    ctx = FrameContext(camera_id="cam-1", task_id="task-1", frame=frame)
    out = op.infer(ctx, {{"frame": frame}}, NodeConfig("cam-1", "n1", params=manifest.default_params()))
    assert isinstance(out.get("detections"), list)
    op.unload()
'''
        return yaml_text, op_py, test_py

    if role == "task_ai":
        yaml_text = f"""\
schema_version: "1.0"
operator_key: "{operator_key}"
version: "{version}"
role: "task_ai"
name: "{name}"
description: "二级业务属性识别算子（由 aegis-op init 生成）"
arch: "amd64"
accelerator: "cpu"
runtime_api_version: "1.0"
entrypoint: "op:{cls_name}"
resources:
  base_vram_mb: 192
  per_stream_vram_mb: 12
  base_ram_mb: 192
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
    - name: "persons"
      type: "detections"
      required: true
      labels: ["person"]
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["abnormal_attr"]
params_schema:
  - key: "conf_threshold"
    label: "判定置信度阈值"
    label_en: "Confidence Threshold"
    type: "number"
    default: 0.55
    min: 0.1
    max: 0.95
    step: 0.05
    merge_strategy: "override"
"""
        op_py = f'''"""二级业务识别算子：{name}（{operator_key}）。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class {cls_name}(BaseAIOperator):
    """基于上游目标框裁剪图像并执行二级分类/属性识别。"""

    def __init__(self) -> None:
        self._session: Any = None

    def load(self, load_ctx: OperatorLoadContext) -> None:
        # TODO: 从 load_ctx.package_dir / "weights" 加载分类模型
        pass

    def infer(
        self,
        ctx: FrameContext,
        inputs: dict[str, Any],
        node_cfg: NodeConfig,
    ) -> dict[str, Any]:
        conf_threshold = float(node_cfg.get_param("conf_threshold", 0.55))
        frame = inputs.get("frame", ctx.frame)
        persons: list[Detection] = list(inputs.get("persons") or [])

        results: list[Detection] = []
        for person in persons:
            _crop = frame.crop_bbox(person.bbox)
            # TODO: 对 _crop 执行模型前向推理
            results.append(
                Detection(
                    bbox=person.clamped_bbox(),
                    label="abnormal_attr",
                    confidence=max(conf_threshold, 0.80),
                    track_id=person.track_id,
                    is_abnormal=True,
                )
            )
        return {{"detections": results}}

    def unload(self) -> None:
        self._session = None
'''
        test_py = f'''from __future__ import annotations

from pathlib import Path

from aegis_runtime.contract import Detection, Frame, FrameContext, NodeConfig, OperatorLoadContext, validate_operator_dir
from op import {cls_name}


def test_{operator_key}_smoke(tmp_path: Path) -> None:
    op_dir = Path(__file__).resolve().parents[1]
    manifest = validate_operator_dir(op_dir)

    op = {cls_name}()
    op.load(OperatorLoadContext("ver-1", op_dir, tmp_path, "cpu", manifest.default_params()))
    frame = Frame(image=None, width=1280, height=720, timestamp_ms=1700000000000, frame_index=1)
    ctx = FrameContext(camera_id="cam-1", task_id="task-1", frame=frame)
    person = Detection(bbox=(0.2, 0.2, 0.4, 0.8), label="person", confidence=0.9, track_id="p-1")
    out = op.infer(
        ctx,
        {{"frame": frame, "persons": [person]}},
        NodeConfig("cam-1", "n2", params=manifest.default_params()),
    )
    assert len(out.get("detections", [])) == 1
    op.unload()
'''
        return yaml_text, op_py, test_py

    # role == "logic"
    yaml_text = f"""\
schema_version: "1.0"
operator_key: "{operator_key}"
version: "{version}"
role: "logic"
name: "{name}"
description: "多源融合逻辑算子（由 aegis-op init 生成）"
arch: "any"
accelerator: "cpu"
runtime_api_version: "1.0"
entrypoint: "op:{cls_name}"
resources:
  base_vram_mb: 0
  per_stream_vram_mb: 0
  base_ram_mb: 32
io_spec:
  inputs:
    - name: "detections"
      type: "detections"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["logic_alert"]
params_schema:
  - key: "min_count"
    label: "触发最少目标数"
    label_en: "Min Target Count"
    type: "integer"
    default: 1
    min: 1
    max: 100
    merge_strategy: "override"
"""
    op_py = f'''"""多源逻辑融合算子：{name}（{operator_key}）。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import BaseLogicOperator, Detection, FrameContext, NodeConfig


class {cls_name}(BaseLogicOperator):
    """每路摄像头独立实例化的逻辑/时序融合算子。"""

    def __init__(self) -> None:
        self._camera_id: str = ""
        self._min_count: int = 1

    def init(self, camera_id: str, node_cfg: NodeConfig) -> None:
        self._camera_id = camera_id
        self._min_count = int(node_cfg.get_param("min_count", 1))

    def process(self, ctx: FrameContext, inputs: dict[str, Any]) -> dict[str, Any]:
        upstream: list[Detection] = list(inputs.get("detections") or [])
        if len(upstream) < self._min_count:
            return {{"detections": []}}

        # TODO: 替换为空间距离、聚众计数、轨迹交叉等逻辑判断
        first = upstream[0]
        alert = Detection(
            bbox=first.clamped_bbox(),
            label="logic_alert",
            confidence=first.confidence,
            track_id=first.track_id,
            is_abnormal=True,
            attributes={{"matched_count": str(len(upstream))}},
        )
        return {{"detections": [alert]}}

    def reset(self) -> None:
        self._camera_id = ""
'''
    test_py = f'''from __future__ import annotations

from pathlib import Path

from aegis_runtime.contract import Detection, Frame, FrameContext, NodeConfig, validate_operator_dir
from op import {cls_name}


def test_{operator_key}_smoke() -> None:
    op_dir = Path(__file__).resolve().parents[1]
    manifest = validate_operator_dir(op_dir)

    op = {cls_name}()
    op.init("cam-1", NodeConfig("cam-1", "n_logic", params=manifest.default_params()))
    frame = Frame(image=None, width=1280, height=720, timestamp_ms=1700000000000, frame_index=1)
    ctx = FrameContext(camera_id="cam-1", task_id="task-1", frame=frame)
    det = Detection(bbox=(0.2, 0.2, 0.4, 0.8), label="person", confidence=0.9, track_id="p-1")
    out = op.process(ctx, {{"detections": [det]}})
    assert len(out.get("detections", [])) == 1
    op.reset()
'''
    return yaml_text, op_py, test_py


def _cmd_init(args: argparse.Namespace) -> int:
    operator_key: str = args.operator_key.strip()
    if not _OP_KEY_RE.match(operator_key):
        raise ValueError(
            f"invalid operator_key {operator_key!r}: must match ^[a-z][a-z0-9_]{{1,63}}$"
        )
    role: str = args.role
    if role not in ALLOWED_ROLES:
        raise ValueError(f"unsupported role {role!r}; allowed: {sorted(ALLOWED_ROLES)}")

    target_dir = (args.out / operator_key).resolve()
    if target_dir.exists() and not args.force:
        raise FileExistsError(f"target directory already exists: {target_dir} (use --force to overwrite)")

    display_name = args.name or operator_key
    yaml_text, op_py, test_py = _render_scaffold(operator_key, role, display_name, args.version)

    (target_dir / "weights").mkdir(parents=True, exist_ok=True)
    (target_dir / "tests").mkdir(parents=True, exist_ok=True)
    (target_dir / "operator.yaml").write_text(yaml_text, encoding="utf-8")
    (target_dir / "op.py").write_text(op_py, encoding="utf-8")
    (target_dir / "weights" / ".gitkeep").write_text("", encoding="utf-8")
    (target_dir / "tests" / "test_op.py").write_text(test_py, encoding="utf-8")

    # Self-check generated manifest immediately
    manifest = validate_operator_dir(target_dir)
    print(f"INITIALIZED: {target_dir} ({manifest.operator_key}@{manifest.version}, role={manifest.role})")
    return 0


def _load_entrypoint_class(op_dir: Path, entrypoint: str) -> type[Any]:
    mod_rel, cls_name = entrypoint.split(":", 1)
    entry_path = resolve_entrypoint_file(op_dir, entrypoint)
    if entry_path is None:
        raise FileNotFoundError(f"entrypoint module for {entrypoint!r} not found in {op_dir}")

    # Preserve the terminal module name (e.g. ".op") so Cython PyInit_<mod> symbol lookup succeeds.
    mod_name = f"aegis_cli_run_{op_dir.name}_{time.time_ns()}.{mod_rel}"
    spec = importlib.util.spec_from_file_location(mod_name, entry_path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"failed to load module spec from {entry_path}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[mod_name] = module
    sys.path.insert(0, str(op_dir))
    try:
        spec.loader.exec_module(module)
    finally:
        sys.modules.pop(mod_name, None)
        if sys.path and sys.path[0] == str(op_dir):
            sys.path.pop(0)

    cls = getattr(module, cls_name, None)
    if cls is None:
        raise AttributeError(f"entrypoint class {cls_name!r} not found in {entry_path}")
    return cls


def _build_frame(image_path: Path | None) -> Frame:
    ts_ms = int(time.time() * 1000)
    if image_path is None:
        return Frame(image=None, width=1280, height=720, timestamp_ms=ts_ms, frame_index=1)
    if not image_path.is_file():
        raise FileNotFoundError(f"image file not found: {image_path}")
    try:
        import cv2  # type: ignore[import-not-found]
    except ImportError as exc:
        raise RuntimeError(
            "opencv-python-headless is required for --image (or pass --mock for synthetic frame)"
        ) from exc
    img = cv2.imread(str(image_path))
    if img is None:
        raise ValueError(f"failed to decode image: {image_path}")
    h, w = img.shape[:2]
    return Frame(image=img, width=int(w), height=int(h), timestamp_ms=ts_ms, frame_index=1)


def _parse_upstream_json(path: Path) -> dict[str, list[Detection]]:
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise ValueError("upstream JSON must be an object mapping port_name -> list[detection]")
    parsed: dict[str, list[Detection]] = {}
    for port_name, items in raw.items():
        if not isinstance(items, list):
            raise ValueError(f"upstream port {port_name!r} must be a list")
        dets: list[Detection] = []
        for idx, item in enumerate(items):
            if not isinstance(item, dict):
                raise ValueError(f"upstream port {port_name!r}[{idx}] must be an object")
            bbox = item.get("bbox", [0.2, 0.2, 0.4, 0.8])
            dets.append(
                Detection(
                    bbox=(float(bbox[0]), float(bbox[1]), float(bbox[2]), float(bbox[3])),
                    label=str(item.get("label", "target")),
                    confidence=float(item.get("confidence", 0.9)),
                    track_id=str(item.get("track_id", f"t-{idx + 1}")),
                    is_abnormal=bool(item.get("is_abnormal", False)),
                    attributes={str(k): str(v) for k, v in dict(item.get("attributes") or {}).items()},
                )
            )
        parsed[port_name] = dets
    return parsed


def _build_inputs(
    manifest: OperatorManifest,
    frame: Frame,
    upstream_json: Path | None,
) -> dict[str, Any]:
    inputs: dict[str, Any] = {}
    upstream_map = _parse_upstream_json(upstream_json) if upstream_json else {}

    for idx, port in enumerate(manifest.io_spec.inputs):
        if port.type == "image":
            inputs[port.name] = frame
            continue
        if port.name in upstream_map:
            inputs[port.name] = upstream_map[port.name]
            continue
        if port.type in {"detections", "tracks"}:
            default_label = (
                port.labels[0]
                if port.labels
                else ("forklift" if "vehicle" in port.name else "person")
            )
            offset = idx * 0.15
            inputs[port.name] = [
                Detection(
                    bbox=(min(0.15 + offset, 0.6), 0.20, min(0.35 + offset, 0.85), 0.80),
                    label=default_label,
                    confidence=0.92,
                    track_id=f"mock-{port.name}-1",
                )
            ]
        else:
            inputs[port.name] = {}
    return inputs


def _serialize_outputs(outputs: dict[str, Any]) -> dict[str, Any]:
    serialized: dict[str, Any] = {}
    for port, value in outputs.items():
        if isinstance(value, list):
            items = []
            for item in value:
                if isinstance(item, Detection):
                    items.append(
                        {
                            "bbox": list(item.clamped_bbox()),
                            "label": item.label,
                            "confidence": round(float(item.confidence), 4),
                            "track_id": item.track_id,
                            "is_abnormal": item.is_abnormal,
                            "attributes": item.attributes,
                        }
                    )
                else:
                    items.append(item)
            serialized[port] = items
        else:
            serialized[port] = value
    return serialized


def _cmd_run(args: argparse.Namespace) -> int:
    op_dir: Path = args.op_dir.resolve()
    manifest = validate_operator_dir(op_dir)
    cls = _load_entrypoint_class(op_dir, manifest.entrypoint)

    params = manifest.default_params()
    if args.params_json:
        override = json.loads(args.params_json)
        if not isinstance(override, dict):
            raise ValueError("--params-json must be a JSON object")
        params.update(override)

    frame = _build_frame(None if args.mock else args.image)
    ctx = FrameContext(camera_id="local-cam", task_id="local-task", frame=frame)
    inputs = _build_inputs(manifest, frame, args.upstream_json)
    node_cfg = NodeConfig(camera_id="local-cam", node_id="local-node", params=params)

    op_inst = cls()
    t0 = time.perf_counter()
    if isinstance(op_inst, BaseAIOperator):
        with tempfile.TemporaryDirectory(prefix="aegis_op_run_") as tmp_work:
            op_inst.load(
                OperatorLoadContext(
                    operator_version_id=f"local-{manifest.operator_key}",
                    package_dir=op_dir,
                    work_dir=Path(tmp_work),
                    device=args.device,
                    default_params=manifest.default_params(),
                )
            )
            try:
                outputs = op_inst.infer(ctx, inputs, node_cfg)
            finally:
                op_inst.unload()
    elif isinstance(op_inst, BaseLogicOperator):
        op_inst.init("local-cam", node_cfg)
        try:
            outputs = op_inst.process(ctx, inputs)
        finally:
            op_inst.reset()
    else:
        raise TypeError(
            f"entrypoint {manifest.entrypoint!r} must inherit BaseAIOperator or BaseLogicOperator"
        )
    latency_ms = round((time.perf_counter() - t0) * 1000.0, 2)

    summary = {
        "operator_key": manifest.operator_key,
        "version": manifest.version,
        "role": manifest.role,
        "latency_ms": latency_ms,
        "outputs": _serialize_outputs(outputs or {}),
    }
    print(json.dumps(summary, ensure_ascii=False, indent=2))
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="aegis-op",
        description="Scaffold, validate, locally run, and pack AegisVision operator packages.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_init = sub.add_parser("init", help="Scaffold a new operator directory")
    p_init.add_argument("operator_key", help="Unique operator key (e.g. helmet_cls)")
    p_init.add_argument(
        "--role",
        choices=sorted(ALLOWED_ROLES),
        default="base_ai",
        help="Operator role (base_ai | task_ai | logic)",
    )
    p_init.add_argument("--out", type=Path, default=Path("."), help="Parent output directory")
    p_init.add_argument("--name", default="", help="Human-readable display name")
    p_init.add_argument("--version", default="v1.0.0", help="Initial semantic version")
    p_init.add_argument("--force", action="store_true", help="Overwrite if directory exists")

    p_val = sub.add_parser("validate", help="Validate an operator directory or .aegisop.tar.gz / .zip archive")
    p_val.add_argument("target", type=Path, help="Operator directory or .aegisop.tar.gz / .zip path")

    p_run = sub.add_parser("run", help="Run an operator locally against an image or synthetic mock frame")
    p_run.add_argument("op_dir", type=Path, help="Operator source directory")
    p_run.add_argument("--image", type=Path, default=None, help="Path to a test image file (requires cv2)")
    p_run.add_argument("--mock", action="store_true", help="Use a synthetic 1280x720 mock frame & upstream detections")
    p_run.add_argument("--upstream-json", type=Path, default=None, help="JSON file mapping upstream port -> detections")
    p_run.add_argument("--params-json", default="", help="Override operator params as JSON object")
    p_run.add_argument("--device", default="cpu", help="Device string passed to OperatorLoadContext (default: cpu)")

    p_gen = sub.add_parser("gen-manifest", help="Generate operator.yaml from @operator_spec in op.py")
    p_gen.add_argument("src_dir", type=Path, help="Operator source directory")

    p_pack = sub.add_parser("pack", help="Pack an operator directory into .aegisop.tar.gz or .zip")
    p_pack.add_argument("src_dir", type=Path, help="Operator source directory")
    p_pack.add_argument("-o", "--output", type=Path, required=True, help="Output archive file path")
    p_pack.add_argument(
        "--gen-manifest",
        action="store_true",
        help="Regenerate operator.yaml from @operator_spec before packing",
    )

    args = parser.parse_args(argv)
    try:
        if args.command == "init":
            return _cmd_init(args)
        if args.command == "gen-manifest":
            data = generate_manifest_for_dir(args.src_dir, write=True)
            print(f"GENERATED: {args.src_dir / 'operator.yaml'} ({data['operator_key']}@{data['version']})")
            return 0
        if args.command == "validate":
            target: Path = args.target
            manifest = (
                validate_operator_dir(target)
                if target.is_dir()
                else validate_archive(target)
            )
            print(
                f"OK: {manifest.operator_key}@{manifest.version} "
                f"role={manifest.role} arch={manifest.arch}/{manifest.accelerator} "
                f"params={len(manifest.params_schema)}"
            )
            return 0
        if args.command == "run":
            return _cmd_run(args)
        if args.command == "pack":
            if args.gen_manifest or not (args.src_dir / "operator.yaml").is_file():
                generate_manifest_for_dir(args.src_dir, write=True)
            out_path, sha = pack_operator(args.src_dir, args.output)
            print(f"PACKED: {out_path} sha256={sha}")
            return 0
    except Exception as exc:  # noqa: BLE001
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
