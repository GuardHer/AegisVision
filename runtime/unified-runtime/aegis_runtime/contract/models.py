"""算子接入契约数据结构（面向算法与逻辑算子开发者的全部结构体）。

坐标系与字段规范（与 AegisVision 平台前端 Canvas 与规则引擎严格一致）：
1. **归一化坐标**：所有顶点 (:class:`Point`) 与检测框 (:attr:`Detection.bbox`) 均采用
   ``[0.0, 1.0]`` 归一化坐标，原点 ``(0.0, 0.0)`` 在画面左上角，``(1.0, 1.0)`` 在右下角。
2. **每路摄像头独立参数**：每个算子实例通过 :class:`NodeConfig` 获取当前摄像头、当前 DAG 节点的专属参数，
   实现“同一份 GPU 权重实例服务多路摄像头，但每路摄像头参数各自独立”。
3. **单帧上下文共享**：同一摄像头单帧内所有 DAG 节点共享同一个 :class:`FrameContext`，
   上游基础算法（如 ``person_det``）每帧只推理一次，下游分支直接从 ``ctx`` 读取结果，避免重复计算。
"""

from __future__ import annotations

from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable


def _clamp01(value: float) -> float:
    v = float(value)
    if v < 0.0:
        return 0.0
    if v > 1.0:
        return 1.0
    return v


@dataclass(frozen=True)
class Point:
    """归一化二维坐标点（范围 ``[0.0, 1.0]``）。"""

    x: float
    y: float

    def to_pixel(self, frame_width: int, frame_height: int) -> tuple[int, int]:
        px = int(round(_clamp01(self.x) * max(0, frame_width)))
        py = int(round(_clamp01(self.y) * max(0, frame_height)))
        return (px, py)


@dataclass(frozen=True)
class ROI:
    """平台下发的感兴趣检测区域（Region of Interest）。"""

    roi_id: str
    name: str
    roi_type: str
    points: list[Point] = field(default_factory=list)

    def is_full_frame(self) -> bool:
        return self.roi_type == "full_frame" or len(self.points) < 3

    def to_pixel_points(self, frame_width: int, frame_height: int) -> list[tuple[int, int]]:
        if self.is_full_frame():
            w, h = max(0, frame_width), max(0, frame_height)
            return [(0, 0), (w, 0), (w, h), (0, h)]
        return [p.to_pixel(frame_width, frame_height) for p in self.points]

    def contains_point(self, x: float, y: float) -> bool:
        if self.is_full_frame():
            return 0.0 <= x <= 1.0 and 0.0 <= y <= 1.0
        inside = False
        pts = self.points
        n = len(pts)
        j = n - 1
        for i in range(n):
            xi, yi = pts[i].x, pts[i].y
            xj, yj = pts[j].x, pts[j].y
            if ((yi > y) != (yj > y)) and (
                x < (xj - xi) * (y - yi) / ((yj - yi) or 1e-12) + xi
            ):
                inside = not inside
            j = i
        return inside


@dataclass(frozen=True)
class GeometryPoint:
    """通用归一化几何点（用于分割多边形、旋转框 OBB 或姿态关键点）。"""

    x: float
    y: float
    score: float = 1.0
    name: str = ""


@dataclass
class Detection:
    """单帧图像中的单个目标检测结果（归一化坐标）。

    - ``bbox`` 始终作为统一外接包络框保留（供 ROI 命中、二级裁剪、前端标签锚点使用）。
    - ``geometry_type`` 指定精细几何形态：``bbox``（默认）、``polygon``（分割轮廓）、
      ``obb``（4 点旋转框）、``keypoints``（姿态估计关键点）。
    - ``points`` 承载对应几何类型的归一化点序列。
    """

    bbox: tuple[float, float, float, float]
    label: str
    confidence: float
    track_id: str = ""
    is_abnormal: bool = False
    attributes: dict[str, str] = field(default_factory=dict)
    pipeline_node_id: str = ""
    operator_version_id: str = ""
    geometry_type: str = "bbox"
    points: list[GeometryPoint] = field(default_factory=list)

    @classmethod
    def from_xyxy_pixels(
        cls,
        x1: float,
        y1: float,
        x2: float,
        y2: float,
        frame_width: int,
        frame_height: int,
        *,
        label: str,
        confidence: float,
        track_id: str = "",
        is_abnormal: bool = False,
        attributes: dict[str, str] | None = None,
    ) -> Detection:
        if frame_width <= 0 or frame_height <= 0:
            raise ValueError("frame_width and frame_height must be positive")
        return cls(
            bbox=(
                _clamp01(min(x1, x2) / frame_width),
                _clamp01(min(y1, y2) / frame_height),
                _clamp01(max(x1, x2) / frame_width),
                _clamp01(max(y1, y2) / frame_height),
            ),
            label=label,
            confidence=_clamp01(confidence),
            track_id=track_id,
            is_abnormal=is_abnormal,
            attributes=dict(attributes) if attributes else {},
        )

    def clamped_bbox(self) -> tuple[float, float, float, float]:
        if len(self.bbox) != 4:
            return (0.0, 0.0, 0.0, 0.0)
        x1, y1, x2, y2 = self.bbox
        return (
            _clamp01(min(x1, x2)),
            _clamp01(min(y1, y2)),
            _clamp01(max(x1, x2)),
            _clamp01(max(y1, y2)),
        )

    def center(self) -> Point:
        x1, y1, x2, y2 = self.clamped_bbox()
        return Point(x=(x1 + x2) / 2.0, y=(y1 + y2) / 2.0)

    def bottom_center(self) -> Point:
        x1, y1, x2, y2 = self.clamped_bbox()
        return Point(x=(x1 + x2) / 2.0, y=y2)


@dataclass
class Frame:
    """由 StreamPool 解码出的单帧图像，带归一化区域裁剪与单次 JPEG 编码缓存。"""

    image: Any
    width: int
    height: int
    timestamp_ms: int
    frame_index: int = 0
    color_format: str = "bgr"
    _jpeg_encoder: Callable[[Any, int], bytes] | None = field(default=None, repr=False)
    _jpeg_cache: dict[int, bytes] = field(default_factory=dict, repr=False)

    def crop_bbox(self, bbox: tuple[float, float, float, float]) -> Any:
        """按归一化边界框 ``(x1, y1, x2, y2)`` 裁剪图像子区（供二级分类算子直接使用）。"""
        if self.image is None or self.width <= 0 or self.height <= 0:
            return None
        x1, y1, x2, y2 = bbox
        px1 = int(round(_clamp01(min(x1, x2)) * self.width))
        py1 = int(round(_clamp01(min(y1, y2)) * self.height))
        px2 = int(round(_clamp01(max(x1, x2)) * self.width))
        py2 = int(round(_clamp01(max(y1, y2)) * self.height))
        if px2 <= px1 or py2 <= py1:
            return None
        try:
            return self.image[py1:py2, px1:px2]
        except Exception:
            return None

    def encode_jpeg(self, quality: int = 85) -> bytes:
        """将当前帧编码为 JPEG 字节流（同帧同质量仅编码一次，后续复用缓存）。"""
        q = max(1, min(100, int(quality)))
        if q in self._jpeg_cache:
            return self._jpeg_cache[q]
        data = b""
        if self._jpeg_encoder is not None:
            try:
                data = self._jpeg_encoder(self.image, q)
            except Exception:
                data = b""
        elif self.image is not None:
            try:
                import cv2  # type: ignore[import-not-found]

                ok, buf = cv2.imencode(".jpg", self.image, [int(cv2.IMWRITE_JPEG_QUALITY), q])
                data = bytes(buf.tobytes()) if ok else b""
            except Exception:
                data = b""
        self._jpeg_cache[q] = data
        return data


@dataclass(frozen=True)
class OperatorLoadContext:
    """算子热加载时传给 :meth:`BaseAIOperator.load` 的只读上下文。"""

    operator_version_id: str
    package_dir: Path
    work_dir: Path
    device: str = "cpu"
    default_params: dict[str, Any] = field(default_factory=dict)


@dataclass(frozen=True)
class NodeConfig:
    """DAG 中单个节点在指定摄像头上的专属配置（实现同一算子在不同摄像头上独立调参）。"""

    camera_id: str
    node_id: str
    params: dict[str, Any] = field(default_factory=dict)
    rois: tuple[ROI, ...] = ()
    min_confidence: float = 0.0

    def get_param(self, key: str, default: Any = None) -> Any:
        val = self.params.get(key, default)
        return default if val is None else val

    def bind_params(self, params_cls: type[Any]) -> Any:
        """将当前节点参数字典强类型绑定为 ``@dataclass`` 或 Pydantic ``BaseModel`` 实例。"""
        import dataclasses

        if dataclasses.is_dataclass(params_cls):
            kwargs: dict[str, Any] = {}
            for f in dataclasses.fields(params_cls):
                if f.name in self.params and self.params[f.name] is not None:
                    kwargs[f.name] = self.params[f.name]
            return params_cls(**kwargs)
        if hasattr(params_cls, "model_validate"):
            return params_cls.model_validate(self.params)
        return params_cls(**self.params)


@dataclass
class FrameContext:
    """单帧 DAG 执行上下文：同一路摄像头单帧内所有算子共享解码图像与上游输出。"""

    camera_id: str
    task_id: str
    frame: Frame
    outputs: dict[str, dict[str, Any]] = field(default_factory=dict)
    timings_ms: dict[str, float] = field(default_factory=dict)

    def set_output(self, node_id: str, port_map: dict[str, Any]) -> None:
        self.outputs[node_id] = dict(port_map)

    def get_output(self, node_id: str, port: str, default: Any = None) -> Any:
        return self.outputs.get(node_id, {}).get(port, default)
