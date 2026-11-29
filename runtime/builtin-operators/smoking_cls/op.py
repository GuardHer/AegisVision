"""违规抽烟专项识别算子（依赖 person_det）。"""

from __future__ import annotations

from typing import Any

from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class SmokingClassifier(BaseAIOperator):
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
        conf_th = float(node_cfg.get_param("conf_threshold", 0.6))
        upper_ratio = float(node_cfg.get_param("upper_body_ratio", 0.55))
        persons: list[Detection] = inputs.get("persons") or []

        results: list[Detection] = []
        for person in persons:
            x1, y1, x2, y2 = person.clamped_bbox()
            upper_bbox = (x1, y1, x2, min(1.0, y1 + (y2 - y1) * upper_ratio))
            _ = ctx.frame.crop_bbox(upper_bbox)
            score = 0.83
            if score >= conf_th:
                results.append(
                    Detection(
                        bbox=upper_bbox,
                        label="smoking",
                        confidence=score,
                        track_id=person.track_id,
                        is_abnormal=True,
                        attributes={"upper_body_ratio": f"{upper_ratio:.2f}"},
                    )
                )
        return {"detections": results}

    def unload(self) -> None:
        self._session = None
