"""单摄像头 DAG 合法性校验、端口类型检查与 Kahn 拓扑排序编译器。"""

from __future__ import annotations

from collections import deque
from dataclasses import dataclass, field
from typing import Any

from aegis_runtime.contract.models import NodeConfig, ROI
from aegis_runtime.contract.operator import BaseLogicOperator
from aegis_runtime.core.operator_pool import LoadedOperatorEntry, OperatorPool


@dataclass(frozen=True)
class DAGNodeSpec:
    node_id: str
    operator_version_id: str
    params: dict[str, Any] = field(default_factory=dict)
    roi_ids: tuple[str, ...] = ()
    min_confidence: float = 0.0
    max_fps: int = 0
    emit_output: bool = True


@dataclass(frozen=True)
class DAGEdgeSpec:
    from_node_id: str
    from_port: str
    to_node_id: str
    to_port: str
    filter_labels: tuple[str, ...] = ()


@dataclass(frozen=True)
class PipelineSpec:
    task_id: str
    camera_id: str
    stream_url: str
    stream_protocol: str
    target_fps: int
    lease_id: str
    lease_ttl_seconds: int
    config_version: int
    rois: list[ROI] = field(default_factory=list)
    nodes: list[DAGNodeSpec] = field(default_factory=list)
    edges: list[DAGEdgeSpec] = field(default_factory=list)


@dataclass
class CompiledNode:
    spec: DAGNodeSpec
    entry: LoadedOperatorEntry
    node_cfg: NodeConfig
    incoming_edges: tuple[DAGEdgeSpec, ...]
    logic_instance: BaseLogicOperator | None = None


@dataclass
class CompiledDAG:
    spec: PipelineSpec
    ordered_nodes: tuple[CompiledNode, ...]
    operator_version_ids: tuple[str, ...]
    roi_map: dict[str, ROI]

    def teardown_logic(self) -> None:
        for cn in self.ordered_nodes:
            if cn.logic_instance is not None:
                try:
                    cn.logic_instance.reset()
                except Exception:
                    pass
                cn.logic_instance = None


def compile_dag(spec: PipelineSpec, operator_pool: OperatorPool) -> CompiledDAG:
    if not spec.nodes:
        raise ValueError("pipeline DAG must contain at least one node")

    roi_map = {r.roi_id: r for r in spec.rois}
    node_map: dict[str, DAGNodeSpec] = {}
    entries: dict[str, LoadedOperatorEntry] = {}

    for node in spec.nodes:
        if not node.node_id:
            raise ValueError("DAG node_id cannot be empty")
        if node.node_id in node_map:
            raise ValueError(f"duplicate DAG node_id: {node.node_id}")
        node_map[node.node_id] = node
        entries[node.node_id] = operator_pool.get(node.operator_version_id)

    incoming: dict[str, list[DAGEdgeSpec]] = {nid: [] for nid in node_map}
    outgoing: dict[str, list[str]] = {nid: [] for nid in node_map}
    in_degree: dict[str, int] = {nid: 0 for nid in node_map}

    for edge in spec.edges:
        if edge.to_node_id not in node_map:
            raise ValueError(f"edge targets unknown node {edge.to_node_id!r}")
        if edge.from_node_id == "__source__":
            incoming[edge.to_node_id].append(edge)
            continue
        if edge.from_node_id not in node_map:
            raise ValueError(f"edge originates from unknown node {edge.from_node_id!r}")
        if edge.from_node_id == edge.to_node_id:
            raise ValueError(f"self-loop edge on node {edge.from_node_id!r}")

        src_entry = entries[edge.from_node_id]
        dst_entry = entries[edge.to_node_id]
        src_ports = {p.name: p.type for p in src_entry.manifest.io_spec.outputs}
        dst_ports = {p.name: p.type for p in dst_entry.manifest.io_spec.inputs}
        if edge.from_port not in src_ports:
            raise ValueError(
                f"node {edge.from_node_id!r} has no output port {edge.from_port!r}"
            )
        if edge.to_port not in dst_ports:
            raise ValueError(
                f"node {edge.to_node_id!r} has no input port {edge.to_port!r}"
            )
        if src_ports[edge.from_port] != dst_ports[edge.to_port]:
            raise ValueError(
                f"port type mismatch on edge {edge.from_node_id}.{edge.from_port} "
                f"({src_ports[edge.from_port]}) -> {edge.to_node_id}.{edge.to_port} "
                f"({dst_ports[edge.to_port]})"
            )

        incoming[edge.to_node_id].append(edge)
        outgoing[edge.from_node_id].append(edge.to_node_id)
        in_degree[edge.to_node_id] += 1

    # Kahn topological sort with cycle detection.
    queue = deque([nid for nid, deg in in_degree.items() if deg == 0])
    topo_ids: list[str] = []
    while queue:
        cur = queue.popleft()
        topo_ids.append(cur)
        for nxt in outgoing[cur]:
            in_degree[nxt] -= 1
            if in_degree[nxt] == 0:
                queue.append(nxt)

    if len(topo_ids) != len(node_map):
        raise ValueError("pipeline DAG contains a cycle")

    compiled_nodes: list[CompiledNode] = []
    op_ver_ids = tuple(sorted({n.operator_version_id for n in spec.nodes}))

    for nid in topo_ids:
        nspec = node_map[nid]
        entry = entries[nid]
        merged_params = dict(entry.manifest.default_params())
        merged_params.update(nspec.params or {})
        node_rois = tuple(roi_map[rid] for rid in nspec.roi_ids if rid in roi_map)
        node_cfg = NodeConfig(
            camera_id=spec.camera_id,
            node_id=nid,
            params=merged_params,
            rois=node_rois,
            min_confidence=float(nspec.min_confidence or 0.0),
        )
        logic_inst: BaseLogicOperator | None = None
        if entry.logic_cls is not None:
            logic_inst = entry.logic_cls()
            logic_inst.init(spec.camera_id, node_cfg)
        compiled_nodes.append(
            CompiledNode(
                spec=nspec,
                entry=entry,
                node_cfg=node_cfg,
                incoming_edges=tuple(incoming[nid]),
                logic_instance=logic_inst,
            )
        )

    return CompiledDAG(
        spec=spec,
        ordered_nodes=tuple(compiled_nodes),
        operator_version_ids=op_ver_ids,
        roi_map=roi_map,
    )
