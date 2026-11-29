"""叉车与车辆检测基础算法算子。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class VehicleDetector(BaseAIOperator):
    thread_safe = False

    def __init__(self) -> None:
        self._session: Any = None

    def load(self, load_ctx: OperatorLoadContext) -> None:
        self._session = None

    def infer(
        self,
        ctx: FrameContext,
        inputs: dict[str, Any],
        node_cfg: NodeConfig,
    ) -> dict[str, Any]:
        conf_th = float(node_cfg.get_param("conf_threshold", 0.45))
        results: list[Detection] = []
        if 0.88 >= conf_th:
            results.append(
                Detection(
                    bbox=(0.45, 0.35, 0.72, 0.86),
                    label="forklift",
                    confidence=0.88,
                    track_id="trk-v1",
                    is_abnormal=False,
                )
            )
        return {"detections": results}

    def unload(self) -> None:
        self._session = None
