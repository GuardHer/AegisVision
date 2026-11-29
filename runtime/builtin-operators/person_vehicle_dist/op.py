"""人车安全距离融合逻辑算子（消费 person_det 与 vehicle_det）。"""

from __future__ import annotations

import math
from typing import Any

from aegis_runtime.contract import BaseLogicOperator, Detection, FrameContext, NodeConfig


class PersonVehicleDistanceLogic(BaseLogicOperator):
    def __init__(self) -> None:
        self._min_distance_norm = 0.25

    def init(self, camera_id: str, node_cfg: NodeConfig) -> None:
        self._min_distance_norm = float(node_cfg.get_param("min_distance_norm", 0.25))

    def process(self, ctx: FrameContext, inputs: dict[str, Any]) -> dict[str, Any]:
        persons: list[Detection] = inputs.get("persons") or []
        vehicles: list[Detection] = inputs.get("vehicles") or []
        alerts: list[Detection] = []

        for person in persons:
            pc = person.bottom_center()
            for vehicle in vehicles:
                vc = vehicle.bottom_center()
                dist = math.hypot(pc.x - vc.x, pc.y - vc.y)
                if dist < self._min_distance_norm:
                    px1, py1, px2, py2 = person.clamped_bbox()
                    vx1, vy1, vx2, vy2 = vehicle.clamped_bbox()
                    union_bbox = (min(px1, vx1), min(py1, vy1), max(px2, vx2), max(py2, vy2))
                    alerts.append(
                        Detection(
                            bbox=union_bbox,
                            label="forklift_proximity",
                            confidence=min(person.confidence, vehicle.confidence),
                            track_id=person.track_id,
                            is_abnormal=True,
                            attributes={"distance_norm": f"{dist:.3f}"},
                        )
                    )
        return {"detections": alerts}

    def reset(self) -> None:
        pass
