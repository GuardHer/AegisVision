from __future__ import annotations

import io
import tarfile
from pathlib import Path

import pytest

from aegis_runtime.cli.aegis_op import main as cli_main
from aegis_runtime.contract.manifest import (
    load_manifest,
    pack_operator,
    validate_archive,
    validate_operator_dir,
)


VALID_PERSON_DET_YAML = """\
schema_version: "1.0"
operator_key: "person_det"
version: "v1.0.0"
role: "base_ai"
name: "人体检测基础算法"
description: "识别画面中的人员位置并输出跟踪编号"
arch: "amd64"
accelerator: "nvidia_cuda"
runtime_api_version: "1.0"
entrypoint: "op:PersonDetector"
resources:
  base_vram_mb: 380
  per_stream_vram_mb: 24
  base_ram_mb: 256
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["person"]
params_schema:
  - key: "conf_threshold"
    label: "检测灵敏度"
    label_en: "Confidence Threshold"
    description: "数值越低越灵敏"
    type: "number"
    default: 0.45
    min: 0.1
    max: 0.95
    step: 0.05
    merge_strategy: "min"
  - key: "enable_tracker"
    label: "启用目标跟踪"
    label_en: "Enable Tracking"
    type: "boolean"
    default: true
    merge_strategy: "or"
  - key: "target_fps"
    label: "分析帧率"
    label_en: "Target FPS"
    type: "integer"
    default: 5
    min: 1
    max: 25
    unit: "FPS"
    merge_strategy: "max"
"""


def _write_valid_op_dir(root: Path, yaml_text: str = VALID_PERSON_DET_YAML) -> Path:
    root.mkdir(parents=True, exist_ok=True)
    (root / "operator.yaml").write_text(yaml_text, encoding="utf-8")
    (root / "op.py").write_text(
        "class PersonDetector:\n    pass\n",
        encoding="utf-8",
    )
    (root / "weights").mkdir(exist_ok=True)
    (root / "weights" / "model.onnx").write_bytes(b"fake-onnx")
    (root / "tests").mkdir(exist_ok=True)
    (root / "tests" / "test_local.py").write_text("assert True\n", encoding="utf-8")
    return root


def test_load_valid_base_ai_manifest(tmp_path: Path) -> None:
    op_dir = _write_valid_op_dir(tmp_path / "person_det")
    m = load_manifest(op_dir / "operator.yaml")
    assert m.operator_key == "person_det"
    assert m.version == "v1.0.0"
    assert m.role == "base_ai"
    assert m.resources.base_vram_mb == 380
    assert m.resources.per_stream_vram_mb == 24
    assert m.default_params() == {
        "conf_threshold": 0.45,
        "enable_tracker": True,
        "target_fps": 5,
    }
    assert m.supported_labels() == ("person",)


def test_reject_invalid_param_default_out_of_range(tmp_path: Path) -> None:
    bad_yaml = VALID_PERSON_DET_YAML.replace("default: 0.45", "default: 1.5")
    op_dir = _write_valid_op_dir(tmp_path / "bad_default", bad_yaml)
    with pytest.raises(ValueError, match="default"):
        validate_operator_dir(op_dir)

    bad_key_yaml = VALID_PERSON_DET_YAML.replace('key: "conf_threshold"', 'key: "Bad-Key!"')
    op_dir2 = _write_valid_op_dir(tmp_path / "bad_key", bad_key_yaml)
    with pytest.raises(ValueError, match="key"):
        validate_operator_dir(op_dir2)


def test_reject_archive_traversal_and_symlink(tmp_path: Path) -> None:
    traversal_tar = tmp_path / "traversal.aegisop.tar.gz"
    with tarfile.open(traversal_tar, "w:gz") as tf:
        data = VALID_PERSON_DET_YAML.encode("utf-8")
        ti = tarfile.TarInfo("operator.yaml")
        ti.size = len(data)
        tf.addfile(ti, io.BytesIO(data))

        evil = tarfile.TarInfo("../evil.txt")
        evil.size = 4
        tf.addfile(evil, io.BytesIO(b"evil"))

    with pytest.raises(ValueError, match="traversal|invalid path"):
        validate_archive(traversal_tar)

    symlink_tar = tmp_path / "symlink.aegisop.tar.gz"
    with tarfile.open(symlink_tar, "w:gz") as tf:
        data = VALID_PERSON_DET_YAML.encode("utf-8")
        ti = tarfile.TarInfo("operator.yaml")
        ti.size = len(data)
        tf.addfile(ti, io.BytesIO(data))

        link = tarfile.TarInfo("op.py")
        link.type = tarfile.SYMTYPE
        link.linkname = "/etc/passwd"
        tf.addfile(link)

    with pytest.raises(ValueError, match="symlink|link"):
        validate_archive(symlink_tar)


def test_reject_nested_root_operator_yaml(tmp_path: Path) -> None:
    nested_tar = tmp_path / "nested.aegisop.tar.gz"
    with tarfile.open(nested_tar, "w:gz") as tf:
        data = VALID_PERSON_DET_YAML.encode("utf-8")
        ti = tarfile.TarInfo("person_det/operator.yaml")
        ti.size = len(data)
        tf.addfile(ti, io.BytesIO(data))

    with pytest.raises(ValueError, match="operator.yaml"):
        validate_archive(nested_tar)


def test_pack_and_validate_roundtrip_and_cli(tmp_path: Path) -> None:
    op_dir = _write_valid_op_dir(tmp_path / "person_det")
    out_file = tmp_path / "person_det.aegisop.tar.gz"

    packed_path, sha256 = pack_operator(op_dir, out_file)
    assert packed_path == out_file
    assert len(sha256) == 64

    # tests/ must be excluded from packed archive
    with tarfile.open(out_file, "r:gz") as tf:
        names = tf.getnames()
    assert "operator.yaml" in names
    assert "op.py" in names
    assert not any(n.startswith("tests/") or n == "tests" for n in names)

    manifest = validate_archive(out_file)
    assert manifest.operator_key == "person_det"
    assert cli_main(["validate", str(out_file)]) == 0


def test_archive_root_dot_dir_allowed_and_entry_limit_enforced(tmp_path: Path) -> None:
    dot_tar = tmp_path / "dot.aegisop.tar.gz"
    with tarfile.open(dot_tar, "w:gz") as tf:
        root_dir = tarfile.TarInfo("./")
        root_dir.type = tarfile.DIRTYPE
        tf.addfile(root_dir)
        y = VALID_PERSON_DET_YAML.encode("utf-8")
        ti = tarfile.TarInfo("./operator.yaml")
        ti.size = len(y)
        tf.addfile(ti, io.BytesIO(y))
        code = b"class PersonDetectorOperator: pass\n"
        tc = tarfile.TarInfo("./op.py")
        tc.size = len(code)
        tf.addfile(tc, io.BytesIO(code))

    m = validate_archive(dot_tar)
    assert m.operator_key == "person_det"

    with pytest.raises(ValueError, match="entry count"):
        validate_archive(dot_tar, max_entries=2)


def test_zip_archive_pack_validate_and_security(tmp_path: Path) -> None:
    import zipfile

    op_dir = _write_valid_op_dir(tmp_path / "person_det_zip")
    out_zip = tmp_path / "person_det.zip"
    packed_path, sha = pack_operator(op_dir, out_zip)
    assert packed_path == out_zip
    assert len(sha) == 64

    m = validate_archive(out_zip)
    assert m.operator_key == "person_det"

    # Path traversal in zip must be rejected
    evil_zip = tmp_path / "evil.zip"
    with zipfile.ZipFile(evil_zip, "w") as zf:
        zf.writestr("operator.yaml", VALID_PERSON_DET_YAML)
        zf.writestr("../escape.py", "boom")
    with pytest.raises(ValueError, match="traversal|invalid path"):
        validate_archive(evil_zip)

    # Symlink in zip must be rejected
    sym_zip = tmp_path / "sym.zip"
    with zipfile.ZipFile(sym_zip, "w") as zf:
        zf.writestr("operator.yaml", VALID_PERSON_DET_YAML)
        zi = zipfile.ZipInfo("op.py")
        zi.external_attr = (0o120777 << 16)
        zf.writestr(zi, "/etc/passwd")
    with pytest.raises(ValueError, match="symlink"):
        validate_archive(sym_zip)


def test_cli_init_validate_and_run_all_roles(tmp_path: Path) -> None:
    for role, key in [("base_ai", "demo_base"), ("task_ai", "demo_task"), ("logic", "demo_logic")]:
        assert cli_main(["init", key, "--role", role, "--out", str(tmp_path)]) == 0
        op_dir = tmp_path / key
        assert (op_dir / "operator.yaml").is_file()
        assert (op_dir / "op.py").is_file()
        assert (op_dir / "tests" / "test_op.py").is_file()
        assert cli_main(["validate", str(op_dir)]) == 0
        assert cli_main(["run", str(op_dir), "--mock"]) == 0


def test_code_first_operator_spec_gen_manifest_bind_params_and_geometry(tmp_path: Path) -> None:
    op_dir = tmp_path / "seg_demo"
    op_dir.mkdir(parents=True)
    (op_dir / "op.py").write_text(
        '''\
from __future__ import annotations
from dataclasses import dataclass
from typing import Any
from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    DetectionsPort,
    FrameContext,
    GeometryPoint,
    ImagePort,
    NodeConfig,
    OperatorLoadContext,
    operator_spec,
    param,
)


@dataclass
class SegParams:
    conf_threshold: float = param(0.5, label="置信度阈值", min=0.1, max=0.95, step=0.05)
    enable_mask: bool = param(True, label="输出多边形轮廓")


@operator_spec(
    operator_key="seg_demo",
    version="v1.0.0",
    role="base_ai",
    name="示例分割算子",
    inputs=[ImagePort("frame")],
    outputs=[DetectionsPort("detections", labels=["person"])],
    params_model=SegParams,
)
class SegDemoOperator(BaseAIOperator):
    def load(self, load_ctx: OperatorLoadContext) -> None:
        pass

    def infer(self, ctx: FrameContext, inputs: dict[str, Any], node_cfg: NodeConfig) -> dict[str, Any]:
        p: SegParams = node_cfg.bind_params(SegParams)
        pts = [GeometryPoint(0.2, 0.2), GeometryPoint(0.4, 0.2), GeometryPoint(0.4, 0.8), GeometryPoint(0.2, 0.8)] if p.enable_mask else []
        return {
            "detections": [
                Detection(
                    bbox=(0.2, 0.2, 0.4, 0.8),
                    label="person",
                    confidence=max(p.conf_threshold, 0.9),
                    geometry_type="polygon",
                    points=pts,
                )
            ]
        }
''',
        encoding="utf-8",
    )

    # No operator.yaml yet -> gen-manifest generates it cleanly from @operator_spec
    assert not (op_dir / "operator.yaml").exists()
    assert cli_main(["gen-manifest", str(op_dir)]) == 0
    assert (op_dir / "operator.yaml").is_file()
    assert cli_main(["validate", str(op_dir)]) == 0
    assert cli_main(["run", str(op_dir), "--mock"]) == 0

    out_zip = tmp_path / "seg_demo.zip"
    assert cli_main(["pack", str(op_dir), "-o", str(out_zip), "--gen-manifest"]) == 0
    assert validate_archive(out_zip).operator_key == "seg_demo"
