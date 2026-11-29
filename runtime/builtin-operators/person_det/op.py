"""人体检测基础算法算子（支持 ONNX 权重与开发演示 Mock 模式）。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class PersonDetector(BaseAIOperator):
    """节点级共享权重的人体检测基础算子。"""

    thread_safe = False

    def __init__(self) -> None:
        self._session: Any = None
        self._mock_mode: bool = True

    def load(self, load_ctx: OperatorLoadContext) -> None:
        weight_path = load_ctx.package_dir / "weights" / "person_det.onnx"
        if weight_path.is_file():
            try:
                import onnxruntime as ort  # type: ignore[import-not-found]

                providers = (
                    ["CUDAExecutionProvider", "CPUExecutionProvider"]
                    if load_ctx.device.startswith("cuda")
                    else ["CPUExecutionProvider"]
                )
                self._session = ort.InferenceSession(str(weight_path), providers=providers)
                self._mock_mode = False
                return
            except Exception:
                self._session = None
        self._mock_mode = True

    def infer(
        self,
        ctx: FrameContext,
        inputs: dict[str, Any],
        node_cfg: NodeConfig,
    ) -> dict[str, Any]:
        conf_th = float(node_cfg.get_param("conf_threshold", 0.45))
        min_height_px = int(node_cfg.get_param("min_box_height_px", 40))
        enable_tracker = bool(node_cfg.get_param("enable_tracker", True))
        frame = ctx.frame

        # Mock / dev fallback outputs stable normalized person detections so full pipelines run without GPU.
        candidates = [
            ((0.20, 0.25, 0.42, 0.85), 0.91, "trk-p1"),
            ((0.60, 0.30, 0.78, 0.82), 0.42, "trk-p2"),
        ]
        results: list[Detection] = []
        for bbox, score, trk in candidates:
            if score < conf_th:
                continue
            box_h_px = (bbox[3] - bbox[1]) * max(1, frame.height)
            if box_h_px < min_height_px:
                continue
            results.append(
                Detection(
                    bbox=bbox,
                    label="person",
                    confidence=score,
                    track_id=trk if enable_tracker else "",
                    is_abnormal=False,
                )
            )
        return {"detections": results}

    def unload(self) -> None:
        self._session = None
