"""统一算子抽象基类（给算法与逻辑算子开发者的唯一编程接口）。

两类算子明确区分实例化粒度与线程安全模型：
1. :class:`BaseAIOperator`（AI 推理算子，对应 ``role = base_ai | task_ai``）：
   - **节点级单例**：同一 ``operator_version_id`` 在一台算力机上只加载 1 份模型权重，
     全机多路摄像头共享显存；每次调用 :meth:`infer` 传入对应摄像头专属的 :class:`NodeConfig`。
   - **严禁在 ``self`` 上保存单路摄像头状态**；默认 ``thread_safe = False``，由 ``OperatorPool``
     自动使用推理锁保护底层模型会话。

2. :class:`BaseLogicOperator`（逻辑/融合算子，对应 ``role = logic``）：
   - **管道节点级实例**：按 ``(camera_id, node_id)`` 独立实例化，仅由当前摄像头执行线程串行调用，
     天然线程安全，可在 ``self`` 中保存该路摄像头的短时序缓存或轨迹状态。
"""

from __future__ import annotations

from abc import ABC, abstractmethod
from typing import Any

from aegis_runtime.contract.models import FrameContext, NodeConfig, OperatorLoadContext


class BaseAIOperator(ABC):
    """节点级共享权重的 AI 推理算子基类（用于 ``base_ai`` 与 ``task_ai`` 算子包）。"""

    #: 底层推理引擎是否原生支持多线程并发前向推理。默认 False，由 OperatorPool 自动加锁。
    thread_safe: bool = False

    @abstractmethod
    def load(self, load_ctx: OperatorLoadContext) -> None:
        """热加载时调用一次：从 ``load_ctx.package_dir / "weights"`` 加载模型权重并完成预热。"""

    @abstractmethod
    def infer(
        self,
        ctx: FrameContext,
        inputs: dict[str, Any],
        node_cfg: NodeConfig,
    ) -> dict[str, Any]:
        """对单帧执行推理并返回端口输出字典（如 ``{"detections": [...]}``）。

        Args:
            ctx: 单帧共享上下文（含原始 :attr:`FrameContext.frame` 与上游节点结果）。
            inputs: 已按 DAG 边过滤装配好的本节点输入端口字典。
            node_cfg: 当前摄像头、当前 DAG 节点的专属超参数与 ROI 配置。
        """

    def unload(self) -> None:
        """引用计数归零并触发热卸载时调用一次：释放模型引用与 GPU 显存。"""


class BaseLogicOperator(ABC):
    """管道级逻辑/融合算子基类（用于 ``logic`` 算子包，每路摄像头独立实例）。"""

    def init(self, camera_id: str, node_cfg: NodeConfig) -> None:
        """管道启动或热更新构造新 DAG 时调用一次，用于初始化该摄像头专属状态。"""

    @abstractmethod
    def process(self, ctx: FrameContext, inputs: dict[str, Any]) -> dict[str, Any]:
        """消费一个或多个上游算子输出，执行空间/逻辑/短时序融合并返回输出端口字典。"""

    def reset(self) -> None:
        """管道停止或热更新切出旧图时调用一次，用于清理单路状态缓存。"""
