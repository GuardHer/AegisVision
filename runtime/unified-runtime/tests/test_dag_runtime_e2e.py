from __future__ import annotations

import json
import threading
import time
from pathlib import Path

import grpc
import pytest

from aegis_runtime.contract import Frame, Point, ROI
from aegis_runtime.core.config import RuntimeConfig
from aegis_runtime.core.dag_compiler import DAGEdgeSpec, DAGNodeSpec, PipelineSpec
from aegis_runtime.core.operator_pool import OperatorPool
from aegis_runtime.core.pipeline_manager import CameraPipelineManager
from aegis_runtime.core.result_bus import ResultBus
from aegis_runtime.core.server import UnifiedRuntimeServer
from aegis_runtime.core.stream_pool import FrameSource, StreamPool
from aegis_runtime.pb import runtime_pb2, runtime_pb2_grpc

BUILTIN_ROOT = Path(__file__).resolve().parents[2] / "operators" / "operators"


def _op_dir(op_key: str) -> Path:
    for sub in ("base", "task", "logic", ""):
        cand = BUILTIN_ROOT / sub / op_key if sub else BUILTIN_ROOT / op_key
        if (cand / "operator.yaml").is_file():
            return cand
    raise FileNotFoundError(f"operator not found under {BUILTIN_ROOT}: {op_key}")


class CountingFrameSource(FrameSource):
    def __init__(self, width: int = 1280, height: int = 720) -> None:
        self._width = width
        self._height = height
        self._idx = 0
        self.open_count = 0
        self.close_count = 0

    def open(self, stream_url: str, protocol: str = "rtsp") -> None:
        self.open_count += 1

    def read(self) -> Frame | None:
        self._idx += 1
        return Frame(
            image=None,
            width=self._width,
            height=self._height,
            timestamp_ms=int(time.time() * 1000),
            frame_index=self._idx,
            _jpeg_encoder=lambda img, q: b"fake-jpeg",
        )

    def close(self) -> None:
        self.close_count += 1


def _make_counting_person_op(root: Path) -> Path:
    root.mkdir(parents=True, exist_ok=True)
    (root / "operator.yaml").write_text(
        """\
schema_version: "1.0"
operator_key: "person_det"
version: "v1.0.0"
role: "base_ai"
name: "Counting Person Detector"
entrypoint: "op:CountingPersonDetector"
resources:
  base_vram_mb: 100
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
    label: "Conf"
    type: "number"
    default: 0.3
    min: 0.1
    max: 0.95
""",
        encoding="utf-8",
    )
    (root / "op.py").write_text(
        """\
from aegis_runtime.contract import BaseAIOperator, Detection, FrameContext, NodeConfig, OperatorLoadContext


class CountingPersonDetector(BaseAIOperator):
    def load(self, load_ctx: OperatorLoadContext) -> None:
        self.call_count = 0
        self.seen_params = []

    def infer(self, ctx: FrameContext, inputs: dict, node_cfg: NodeConfig) -> dict:
        self.call_count += 1
        self.seen_params.append((node_cfg.camera_id, dict(node_cfg.params)))
        return {
            "detections": [
                Detection(bbox=(0.1, 0.2, 0.3, 0.8), label="person", confidence=0.85, track_id="trk-1"),
                Detection(bbox=(0.6, 0.2, 0.8, 0.8), label="person", confidence=0.40, track_id="trk-2"),
            ]
        }
""",
        encoding="utf-8",
    )
    return root


def test_shared_base_operator_runs_once_per_frame_with_branch_filter_and_throttle(tmp_path: Path) -> None:
    person_pkg = _make_counting_person_op(tmp_path / "person_det")
    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    person_entry = pool.load_operator("ver-person", person_pkg)
    pool.load_operator("ver-helmet", _op_dir("helmet_cls"))
    pool.load_operator("ver-smoking", _op_dir("smoking_cls"))

    bus = ResultBus(max_queue_size=64, heartbeat_interval_s=0.5)
    streams = StreamPool(source_factory=lambda u, p: CountingFrameSource(), poll_interval_s=0.005)
    mgr = CameraPipelineManager(operator_pool=pool, stream_pool=streams, result_bus=bus)

    try:
        spec = PipelineSpec(
            task_id="task-1",
            camera_id="cam-1",
            stream_url="rtsp://127.0.0.1/cam1",
            stream_protocol="rtsp",
            target_fps=20,
            lease_id="lease-1",
            lease_ttl_seconds=30,
            config_version=1,
            rois=[ROI(roi_id="roi-full", name="All", roi_type="full_frame")],
            nodes=[
                DAGNodeSpec(
                    node_id="n_person",
                    operator_version_id="ver-person",
                    params={"conf_threshold": 0.3},
                    emit_output=False,
                ),
                DAGNodeSpec(
                    node_id="n_helmet",
                    operator_version_id="ver-helmet",
                    params={"conf_threshold": 0.5, "head_crop_ratio": 0.35},
                    min_confidence=0.5,
                    max_fps=0,
                    emit_output=True,
                ),
                DAGNodeSpec(
                    node_id="n_smoking",
                    operator_version_id="ver-smoking",
                    params={"conf_threshold": 0.5, "upper_body_ratio": 0.5},
                    min_confidence=0.3,
                    max_fps=2,
                    emit_output=True,
                ),
            ],
            edges=[
                DAGEdgeSpec("n_person", "detections", "n_helmet", "persons", ("person",)),
                DAGEdgeSpec("n_person", "detections", "n_smoking", "persons", ("person",)),
            ],
        )
        mgr.upsert_pipeline(spec)

        collected = []
        deadline = time.monotonic() + 1.5
        while time.monotonic() < deadline and len(collected) < 6:
            item = bus.pop(timeout=0.05)
            if item is not None and not item.is_heartbeat:
                collected.append(item)

        assert len(collected) >= 4
        # person_det must be called roughly once per emitted frame (not 2x for 2 branches!)
        person_calls = person_entry.ai_instance.call_count
        assert person_calls <= len(collected) + 3

        # n_helmet only gets person >= 0.5 (1 person -> 1 no_helmet per frame)
        helmet_counts = [
            sum(1 for d in f.detections if d.pipeline_node_id == "n_helmet")
            for f in collected
        ]
        assert all(c == 1 for c in helmet_counts)

        # n_smoking gets both persons (>= 0.3) when it runs, and is throttled (does NOT run on every frame)
        smoking_counts = [
            sum(1 for d in f.detections if d.pipeline_node_id == "n_smoking")
            for f in collected
        ]
        assert any(c == 2 for c in smoking_counts)
        assert any(c == 0 for c in smoking_counts)

        # Abnormal frame automatically attaches single cached JPEG snapshot
        assert collected[0].snapshot_jpeg == b"fake-jpeg"
    finally:
        mgr.stop_all()
        streams.release_all()


def test_two_cameras_share_one_ai_operator_with_different_params_and_zero_downtime_hot_swap(
    tmp_path: Path,
) -> None:
    person_pkg = _make_counting_person_op(tmp_path / "person_det")
    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    pool.load_operator("ver-person", person_pkg)
    pool.load_operator("ver-helmet", _op_dir("helmet_cls"))
    pool.load_operator("ver-smoking", _op_dir("smoking_cls"))

    sources: dict[str, CountingFrameSource] = {}

    def src_factory(url: str, proto: str) -> FrameSource:
        s = CountingFrameSource()
        sources[url] = s
        return s

    bus = ResultBus(max_queue_size=64, heartbeat_interval_s=0.5)
    streams = StreamPool(source_factory=src_factory, poll_interval_s=0.005)
    mgr = CameraPipelineManager(operator_pool=pool, stream_pool=streams, result_bus=bus)

    try:
        def make_spec(cam_id: str, ratio: float, ver: int, include_smoking: bool = False) -> PipelineSpec:
            nodes = [
                DAGNodeSpec("n_person", "ver-person", {"conf_threshold": 0.3}, emit_output=False),
                DAGNodeSpec(
                    "n_helmet",
                    "ver-helmet",
                    {"conf_threshold": 0.5, "head_crop_ratio": ratio},
                    min_confidence=0.5,
                    emit_output=True,
                ),
            ]
            edges = [DAGEdgeSpec("n_person", "detections", "n_helmet", "persons", ("person",))]
            if include_smoking:
                nodes.append(
                    DAGNodeSpec("n_smoking", "ver-smoking", {"conf_threshold": 0.5}, emit_output=True)
                )
                edges.append(DAGEdgeSpec("n_person", "detections", "n_smoking", "persons", ("person",)))
            return PipelineSpec(
                task_id=f"task-{cam_id}",
                camera_id=cam_id,
                stream_url=f"rtsp://127.0.0.1/{cam_id}",
                stream_protocol="rtsp",
                target_fps=20,
                lease_id=f"lease-{cam_id}",
                lease_ttl_seconds=30,
                config_version=ver,
                nodes=nodes,
                edges=edges,
            )

        mgr.upsert_pipeline(make_spec("cam-1", 0.35, 1))
        mgr.upsert_pipeline(make_spec("cam-2", 0.45, 1))
        assert pool.get("ver-helmet").ref_count == 2
        assert pool.get("ver-person").ref_count == 2

        seen_ratios: dict[str, set[str]] = {"cam-1": set(), "cam-2": set()}
        deadline = time.monotonic() + 1.5
        while time.monotonic() < deadline and not (seen_ratios["cam-1"] and seen_ratios["cam-2"]):
            item = bus.pop(timeout=0.05)
            if item and not item.is_heartbeat:
                for d in item.detections:
                    if "head_crop_ratio" in d.attributes:
                        seen_ratios[item.camera_id].add(d.attributes["head_crop_ratio"])
        assert "0.35" in seen_ratios["cam-1"]
        assert "0.45" in seen_ratios["cam-2"]

        # Hot-swap cam-1 to v2 (adding smoking) MUST NOT reopen RTSP stream
        mgr.upsert_pipeline(make_spec("cam-1", 0.40, 2, include_smoking=True))
        assert sources["rtsp://127.0.0.1/cam-1"].open_count == 1
        assert sources["rtsp://127.0.0.1/cam-1"].close_count == 0
        assert pool.get("ver-smoking").ref_count == 1

        # Invalid hot-swap (missing operator) MUST fail & keep v2 running and ref_counts intact
        bad_spec = PipelineSpec(
            task_id="task-cam-1",
            camera_id="cam-1",
            stream_url="rtsp://127.0.0.1/cam-1",
            stream_protocol="rtsp",
            target_fps=20,
            lease_id="lease-cam-1",
            lease_ttl_seconds=30,
            config_version=3,
            nodes=[DAGNodeSpec("n_bad", "ver-does-not-exist", emit_output=True)],
            edges=[],
        )
        with pytest.raises((KeyError, ValueError)):
            mgr.upsert_pipeline(bad_spec)
        assert pool.get("ver-smoking").ref_count == 1
        assert sources["rtsp://127.0.0.1/cam-1"].close_count == 0

        # Hot-swap cam-1 back to v4 without smoking releases ver-smoking ref cleanly
        mgr.upsert_pipeline(make_spec("cam-1", 0.35, 4, include_smoking=False))
        assert pool.get("ver-smoking").ref_count == 0
    finally:
        mgr.stop_all()
        streams.release_all()
    assert pool.get("ver-person").ref_count == 0
    assert pool.get("ver-helmet").ref_count == 0


def test_lease_watchdog_revokes_expired_pipeline_and_releases_refs(tmp_path: Path) -> None:
    pool = OperatorPool(work_root=tmp_path / "work", device="cpu")
    pool.load_operator("ver-person", _op_dir("person_det"))
    bus = ResultBus(max_queue_size=32, heartbeat_interval_s=0.5)
    streams = StreamPool(source_factory=lambda u, p: CountingFrameSource(), poll_interval_s=0.01)
    mgr = CameraPipelineManager(
        operator_pool=pool,
        stream_pool=streams,
        result_bus=bus,
        lease_scan_interval_s=0.05,
    )
    try:
        mgr.upsert_pipeline(
            PipelineSpec(
                task_id="task-exp",
                camera_id="cam-exp",
                stream_url="rtsp://127.0.0.1/exp",
                stream_protocol="rtsp",
                target_fps=10,
                lease_id="lease-exp",
                lease_ttl_seconds=1,
                config_version=1,
                nodes=[DAGNodeSpec("n_person", "ver-person", emit_output=True)],
                edges=[],
            )
        )
        assert pool.get("ver-person").ref_count == 1
        mgr.expire_lease_now_for_test("cam-exp")

        deadline = time.monotonic() + 1.5
        while time.monotonic() < deadline and pool.get("ver-person").ref_count > 0:
            time.sleep(0.02)
        assert pool.get("ver-person").ref_count == 0
        assert streams.active_count() == 0
    finally:
        mgr.stop_all()
        streams.release_all()


def test_grpc_server_load_upsert_stream_unload_roundtrip(tmp_path: Path) -> None:
    cfg = RuntimeConfig(
        listen_addr="127.0.0.1:0",
        device="cpu",
        work_dir=tmp_path / "work",
        heartbeat_interval_s=0.2,
        lease_scan_interval_s=0.5,
    )
    server = UnifiedRuntimeServer(
        config=cfg,
        stream_source_factory=lambda u, p: CountingFrameSource(),
    )
    bound_addr = server.start()
    try:
        with grpc.insecure_channel(bound_addr) as ch:
            stub = runtime_pb2_grpc.UnifiedOperatorRuntimeStub(ch)

            h = stub.Health(runtime_pb2.HealthRequest())
            assert h.ready is True

            r1 = stub.LoadOperator(
                runtime_pb2.LoadOperatorRequest(
                    operator_version_id="ver-person",
                    package_dir=str(_op_dir("person_det")),
                )
            )
            assert r1.accepted is True

            r2 = stub.LoadOperator(
                runtime_pb2.LoadOperatorRequest(
                    operator_version_id="ver-helmet",
                    package_dir=str(_op_dir("helmet_cls")),
                )
            )
            assert r2.accepted is True

            up = stub.UpsertPipeline(
                runtime_pb2.UpsertPipelineRequest(
                    task_id="t-grpc",
                    camera_id="cam-grpc",
                    stream_url="rtsp://127.0.0.1/grpc",
                    stream_protocol="rtsp",
                    lease_id="lease-grpc",
                    lease_ttl_seconds=30,
                    config_version=1,
                    dag=runtime_pb2.RuntimePipelineDAG(
                        target_fps=15,
                        nodes=[
                            runtime_pb2.RuntimeDAGNode(
                                node_id="n_person",
                                operator_version_id="ver-person",
                                params_json=json.dumps({"conf_threshold": 0.4}),
                                emit_output=False,
                            ),
                            runtime_pb2.RuntimeDAGNode(
                                node_id="n_helmet",
                                operator_version_id="ver-helmet",
                                params_json=json.dumps({"conf_threshold": 0.5}),
                                emit_output=True,
                            ),
                        ],
                        edges=[
                            runtime_pb2.RuntimeDAGEdge(
                                from_node_id="n_person",
                                from_port="detections",
                                to_node_id="n_helmet",
                                to_port="persons",
                                filter_labels=["person"],
                            )
                        ],
                    ),
                )
            )
            assert up.accepted is True

            # Unload while referenced MUST be rejected
            u_fail = stub.UnloadOperator(
                runtime_pb2.UnloadOperatorRequest(operator_version_id="ver-helmet")
            )
            assert u_fail.accepted is False

            # Receive at least one detection result over StreamResults
            stream = stub.StreamResults(runtime_pb2.StreamResultsRequest(), timeout=3.0)
            got_det = False
            for msg in stream:
                if msg.camera_id == "cam-grpc" and len(msg.detections) > 0:
                    assert msg.detections[0].pipeline_node_id == "n_helmet"
                    assert msg.detections[0].operator_version_id == "ver-helmet"
                    got_det = True
                    break
            stream.cancel()
            assert got_det

            rm = stub.RemovePipeline(
                runtime_pb2.RemovePipelineRequest(task_id="t-grpc", camera_id="cam-grpc", reason="done")
            )
            assert rm.accepted is True

            u_ok = stub.UnloadOperator(
                runtime_pb2.UnloadOperatorRequest(operator_version_id="ver-helmet")
            )
            assert u_ok.accepted is True
    finally:
        server.stop()
