from __future__ import annotations

import importlib.util
from pathlib import Path

from aegis_runtime.contract import (
    Frame,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
    pack_operator,
    validate_archive,
    validate_operator_dir,
)

BUILTIN_ROOT = Path(__file__).resolve().parents[2] / "operators" / "operators"
EXPECTED_OPERATORS = [
    ("person_det", "base_ai"),
    ("vehicle_det", "base_ai"),
    ("helmet_cls", "task_ai"),
    ("smoking_cls", "task_ai"),
    ("person_vehicle_dist", "logic"),
]


def _op_dir(op_key: str) -> Path:
    for sub in ("base", "task", "logic", ""):
        cand = BUILTIN_ROOT / sub / op_key if sub else BUILTIN_ROOT / op_key
        if (cand / "operator.yaml").is_file():
            return cand
    raise FileNotFoundError(f"operator not found under {BUILTIN_ROOT}: {op_key}")


def _load_entrypoint_cls(op_dir: Path, entrypoint: str):
    import sys

    mod_rel, cls_name = entrypoint.split(":", 1)
    py_path = op_dir / (mod_rel.replace(".", "/") + ".py")
    mod_name = f"test_builtin_{op_dir.name}"
    spec = importlib.util.spec_from_file_location(mod_name, py_path)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[mod_name] = mod
    spec.loader.exec_module(mod)
    return getattr(mod, cls_name)


def test_all_builtin_operators_pass_manifest_validation_and_pack(tmp_path: Path) -> None:
    for op_key, expected_role in EXPECTED_OPERATORS:
        op_dir = _op_dir(op_key)
        manifest = validate_operator_dir(op_dir)
        assert manifest.operator_key == op_key
        assert manifest.role == expected_role
        assert len(manifest.params_schema) >= 1

        archive_path = tmp_path / f"{op_key}.aegisop.tar.gz"
        packed, sha = pack_operator(op_dir, archive_path)
        assert packed.is_file()
        assert len(sha) == 64
        verified = validate_archive(packed)
        assert verified.operator_key == op_key


def test_person_det_feeds_helmet_smoking_and_vehicle_distance(tmp_path: Path) -> None:
    frame = Frame(image=None, width=1280, height=720, timestamp_ms=1700000000000, frame_index=1)
    ctx = FrameContext(camera_id="cam-1", task_id="task-1", frame=frame)

    person_dir = _op_dir("person_det")
    person_manifest = validate_operator_dir(person_dir)
    person_op = _load_entrypoint_cls(person_dir, person_manifest.entrypoint)()
    person_op.load(
        OperatorLoadContext("ver-person", person_dir, tmp_path / "w1", "cpu", person_manifest.default_params())
    )
    person_out = person_op.infer(
        ctx,
        {"frame": frame},
        NodeConfig("cam-1", "n_person", params={"conf_threshold": 0.4, "enable_tracker": True}),
    )
    persons = person_out["detections"]
    assert len(persons) >= 1
    assert persons[0].label == "person"
    assert persons[0].track_id != ""

    helmet_dir = _op_dir("helmet_cls")
    helmet_manifest = validate_operator_dir(helmet_dir)
    helmet_op = _load_entrypoint_cls(helmet_dir, helmet_manifest.entrypoint)()
    helmet_op.load(
        OperatorLoadContext("ver-helmet", helmet_dir, tmp_path / "w2", "cpu", helmet_manifest.default_params())
    )
    helmet_out = helmet_op.infer(
        ctx,
        {"frame": frame, "persons": persons},
        NodeConfig("cam-1", "n_helmet", params={"conf_threshold": 0.5, "head_crop_ratio": 0.35}),
    )
    assert len(helmet_out["detections"]) >= 1
    assert helmet_out["detections"][0].label in {"helmet", "no_helmet"}
    assert helmet_out["detections"][0].track_id == persons[0].track_id

    smoking_dir = _op_dir("smoking_cls")
    smoking_manifest = validate_operator_dir(smoking_dir)
    smoking_op = _load_entrypoint_cls(smoking_dir, smoking_manifest.entrypoint)()
    smoking_op.load(
        OperatorLoadContext("ver-smoking", smoking_dir, tmp_path / "w3", "cpu", smoking_manifest.default_params())
    )
    smoking_out = smoking_op.infer(
        ctx,
        {"frame": frame, "persons": persons},
        NodeConfig("cam-1", "n_smoking", params={"conf_threshold": 0.5, "upper_body_ratio": 0.5}),
    )
    assert len(smoking_out["detections"]) >= 1
    assert smoking_out["detections"][0].label == "smoking"
    assert smoking_out["detections"][0].is_abnormal is True

    vehicle_dir = _op_dir("vehicle_det")
    vehicle_manifest = validate_operator_dir(vehicle_dir)
    vehicle_op = _load_entrypoint_cls(vehicle_dir, vehicle_manifest.entrypoint)()
    vehicle_op.load(
        OperatorLoadContext("ver-vehicle", vehicle_dir, tmp_path / "w4", "cpu", vehicle_manifest.default_params())
    )
    vehicles = vehicle_op.infer(
        ctx,
        {"frame": frame},
        NodeConfig("cam-1", "n_vehicle", params={"conf_threshold": 0.4}),
    )["detections"]
    assert len(vehicles) >= 1
    assert vehicles[0].label == "forklift"

    dist_dir = _op_dir("person_vehicle_dist")
    dist_manifest = validate_operator_dir(dist_dir)
    dist_op = _load_entrypoint_cls(dist_dir, dist_manifest.entrypoint)()
    dist_op.init("cam-1", NodeConfig("cam-1", "n_dist", params={"min_distance_norm": 0.5}))
    dist_out = dist_op.process(ctx, {"persons": persons, "vehicles": vehicles})
    assert len(dist_out["detections"]) >= 1
    assert dist_out["detections"][0].label == "forklift_proximity"
    assert dist_out["detections"][0].is_abnormal is True
