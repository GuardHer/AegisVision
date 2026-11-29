from __future__ import annotations

import sys
from pathlib import Path

import pytest

from aegis_runtime.contract import Frame, FrameContext, NodeConfig
from aegis_runtime.core.operator_pool import OperatorPool


def _make_same_filename_op_pkg(root: Path, op_key: str, tag_value: str) -> Path:
    root.mkdir(parents=True, exist_ok=True)
    (root / "operator.yaml").write_text(
        f"""\
schema_version: "1.0"
operator_key: "{op_key}"
version: "v1.0.0"
role: "base_ai"
name: "Test {op_key}"
entrypoint: "op:MyOp"
resources:
  base_vram_mb: 128
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["person"]
""",
        encoding="utf-8",
    )
    (root / "src").mkdir(exist_ok=True)
    (root / "src" / "__init__.py").write_text("", encoding="utf-8")
    (root / "src" / "helper.py").write_text(
        f'TAG = "{tag_value}"\n',
        encoding="utf-8",
    )
    (root / "op.py").write_text(
        """\
from aegis_runtime.contract import BaseAIOperator, Detection, FrameContext, NodeConfig, OperatorLoadContext
from .src.helper import TAG


class MyOp(BaseAIOperator):
    unloaded = False

    def load(self, load_ctx: OperatorLoadContext) -> None:
        self.tag = TAG
        self.loaded_dir = str(load_ctx.package_dir)

    def infer(self, ctx: FrameContext, inputs: dict, node_cfg: NodeConfig) -> dict:
        return {
            "detections": [
                Detection(bbox=(0.1, 0.1, 0.2, 0.2), label="person", confidence=0.9, attributes={"tag": self.tag})
            ]
        }

    def unload(self) -> None:
        self.unloaded = True
""",
        encoding="utf-8",
    )
    return root


def test_load_two_operators_with_same_filenames_isolated(tmp_path: Path) -> None:
    pkg_a = _make_same_filename_op_pkg(tmp_path / "pkg_a", "op_alpha", "ALPHA_V1")
    pkg_b = _make_same_filename_op_pkg(tmp_path / "pkg_b", "op_beta", "BETA_V2")

    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    entry_a = pool.load_operator("ver-a-1", pkg_a)
    entry_b = pool.load_operator("ver-b-2", pkg_b)

    ctx = FrameContext(
        camera_id="cam-1",
        task_id="t-1",
        frame=Frame(image=None, width=640, height=360, timestamp_ms=1),
    )
    out_a = entry_a.ai_instance.infer(ctx, {}, NodeConfig("cam-1", "n1"))
    out_b = entry_b.ai_instance.infer(ctx, {}, NodeConfig("cam-1", "n2"))
    assert out_a["detections"][0].attributes["tag"] == "ALPHA_V1"
    assert out_b["detections"][0].attributes["tag"] == "BETA_V2"


def test_unload_rejected_when_ref_count_positive_and_purges_modules_when_zero(tmp_path: Path) -> None:
    pkg = _make_same_filename_op_pkg(tmp_path / "pkg_c", "op_gamma", "GAMMA")
    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    entry = pool.load_operator("ver-gamma-1", pkg)
    instance = entry.ai_instance
    assert instance is not None

    pool.acquire_refs(["ver-gamma-1"])
    assert pool.get("ver-gamma-1").ref_count == 1
    with pytest.raises(RuntimeError, match="in use"):
        pool.unload_operator("ver-gamma-1")

    pool.release_refs(["ver-gamma-1"])
    assert pool.get("ver-gamma-1").ref_count == 0

    pool.unload_operator("ver-gamma-1")
    assert instance.unloaded is True
    assert not any(k.startswith("aegis_op_ver_gamma_1") for k in sys.modules)
    with pytest.raises(KeyError):
        pool.get("ver-gamma-1")


def test_acquire_refs_atomic_rollback_on_missing(tmp_path: Path) -> None:
    pkg = _make_same_filename_op_pkg(tmp_path / "pkg_d", "op_delta", "DELTA")
    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    pool.load_operator("ver-delta-1", pkg)

    with pytest.raises(KeyError):
        pool.acquire_refs(["ver-delta-1", "ver-missing"])
    assert pool.get("ver-delta-1").ref_count == 0
