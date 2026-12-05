"""UnifiedOperatorRuntime gRPC 服务端。"""

from __future__ import annotations

import json
import logging
import signal
import threading
from concurrent import futures
from pathlib import Path
from typing import Callable

import grpc

from aegis_runtime.contract.models import Point, ROI
from aegis_runtime.core.config import RuntimeConfig
from aegis_runtime.core.dag_compiler import DAGEdgeSpec, DAGNodeSpec, PipelineSpec
from aegis_runtime.core.gpu_monitor import sample_hardware_profile
from aegis_runtime.core.logging_json import TraceIDServerInterceptor
from aegis_runtime.core.operator_pool import OperatorPool
from aegis_runtime.core.pipeline_manager import CameraPipelineManager
from aegis_runtime.core.result_bus import ResultBus
from aegis_runtime.core.stream_pool import FrameSource, StreamPool
from aegis_runtime.pb import runtime_pb2, runtime_pb2_grpc

logger = logging.getLogger(__name__)


def _proto_to_pipeline_spec(req: runtime_pb2.UpsertPipelineRequest) -> PipelineSpec:
    dag = req.dag
    rois = [
        ROI(
            roi_id=r.roi_id,
            name=r.name,
            roi_type=r.roi_type or "polygon",
            points=[Point(x=float(p.x), y=float(p.y)) for p in r.points],
        )
        for r in dag.rois
    ]
    nodes: list[DAGNodeSpec] = []
    for n in dag.nodes:
        params = {}
        if n.params_json:
            parsed = json.loads(n.params_json)
            if isinstance(parsed, dict):
                params = parsed
        nodes.append(
            DAGNodeSpec(
                node_id=n.node_id,
                operator_version_id=n.operator_version_id,
                params=params,
                roi_ids=tuple(n.roi_ids),
                min_confidence=float(n.min_confidence),
                max_fps=int(n.max_fps),
                emit_output=bool(n.emit_output),
            )
        )
    edges = [
        DAGEdgeSpec(
            from_node_id=e.from_node_id,
            from_port=e.from_port,
            to_node_id=e.to_node_id,
            to_port=e.to_port,
            filter_labels=tuple(e.filter_labels),
        )
        for e in dag.edges
    ]
    return PipelineSpec(
        task_id=req.task_id,
        camera_id=req.camera_id,
        stream_url=req.stream_url,
        stream_protocol=req.stream_protocol or "rtsp",
        target_fps=int(dag.target_fps or 5),
        lease_id=req.lease_id,
        lease_ttl_seconds=int(req.lease_ttl_seconds or 30),
        config_version=int(req.config_version or 1),
        rois=rois,
        nodes=nodes,
        edges=edges,
    )


class _RuntimeServicer(runtime_pb2_grpc.UnifiedOperatorRuntimeServicer):
    def __init__(
        self,
        config: RuntimeConfig,
        operator_pool: OperatorPool,
        pipeline_manager: CameraPipelineManager,
        result_bus: ResultBus,
    ) -> None:
        self._config = config
        self._operator_pool = operator_pool
        self._pipeline_manager = pipeline_manager
        self._result_bus = result_bus

    def Health(self, request, context):
        hw = sample_hardware_profile(self._config.device)
        return runtime_pb2.HealthResponse(
            ready=True,
            runtime_version=self._config.runtime_version,
            hardware=runtime_pb2.RuntimeHardwareProfile(
                arch=hw.arch,
                accelerator=hw.accelerator,
                gpu_model=hw.gpu_model,
                cuda_version=hw.cuda_version,
                runtime_api_version=self._config.runtime_api_version,
                vram_total_mb=hw.vram_total_mb,
                vram_free_mb=hw.vram_free_mb,
                max_video_streams=self._config.max_video_streams,
            ),
            active_pipelines=self._pipeline_manager.active_count(),
            loaded_operators=len(self._operator_pool.list_operators()),
        )

    def LoadOperator(self, request, context):
        try:
            entry = self._operator_pool.load_operator(
                request.operator_version_id,
                Path(request.package_dir),
            )
            return runtime_pb2.LoadOperatorResponse(
                accepted=True,
                actual_vram_mb=entry.actual_vram_mb,
            )
        except Exception as exc:  # noqa: BLE001
            return runtime_pb2.LoadOperatorResponse(
                accepted=False,
                error_message=str(exc),
            )

    def UnloadOperator(self, request, context):
        try:
            self._operator_pool.unload_operator(request.operator_version_id)
            return runtime_pb2.UnloadOperatorResponse(accepted=True)
        except Exception as exc:  # noqa: BLE001
            return runtime_pb2.UnloadOperatorResponse(
                accepted=False,
                error_message=str(exc),
            )

    def ListOperators(self, request, context):
        items = [
            runtime_pb2.RuntimeOperatorInfo(
                operator_version_id=e.operator_version_id,
                operator_key=e.manifest.operator_key,
                version=e.manifest.version,
                role=e.manifest.role,
                state=e.state,
                actual_vram_mb=e.actual_vram_mb,
                ref_count=e.ref_count,
                error_message=e.error_message,
            )
            for e in self._operator_pool.list_operators()
        ]
        return runtime_pb2.ListOperatorsResponse(operators=items)

    def UpsertPipeline(self, request, context):
        try:
            spec = _proto_to_pipeline_spec(request)
            self._pipeline_manager.upsert_pipeline(spec)
            return runtime_pb2.UpsertPipelineResponse(accepted=True)
        except Exception as exc:  # noqa: BLE001
            return runtime_pb2.UpsertPipelineResponse(
                accepted=False,
                error_message=str(exc),
            )

    def RemovePipeline(self, request, context):
        try:
            self._pipeline_manager.remove_pipeline(request.camera_id, request.reason)
            return runtime_pb2.RemovePipelineResponse(accepted=True)
        except Exception as exc:  # noqa: BLE001
            return runtime_pb2.RemovePipelineResponse(
                accepted=False,
                error_message=str(exc),
            )

    def RenewLease(self, request, context):
        ok = self._pipeline_manager.renew_lease(
            camera_id=request.camera_id,
            lease_id=request.lease_id,
            lease_ttl_seconds=request.lease_ttl_seconds,
            refreshed_stream_url=request.refreshed_stream_url,
        )
        return runtime_pb2.RenewLeaseResponse(
            accepted=ok,
            error_message="" if ok else "pipeline not found or lease mismatch",
        )

    def StreamResults(self, request, context):
        while context.is_active():
            item = self._result_bus.pop(timeout=0.2)
            if item is None:
                continue
            yield runtime_pb2.PipelineFrameResult(
                task_id=item.task_id,
                camera_id=item.camera_id,
                timestamp_ms=item.timestamp_ms,
                frame_width=item.frame_width,
                frame_height=item.frame_height,
                is_heartbeat=item.is_heartbeat,
                detections=[
                    runtime_pb2.RuntimeDetection(
                        bbox=list(d.bbox),
                        label=d.label,
                        confidence=float(d.confidence),
                        track_id=d.track_id,
                        is_abnormal=d.is_abnormal,
                        attributes=d.attributes,
                        pipeline_node_id=d.pipeline_node_id,
                        operator_version_id=d.operator_version_id,
                        geometry_type=d.geometry_type or "bbox",
                        points=[
                            runtime_pb2.GeometryPoint(
                                x=float(pt.x),
                                y=float(pt.y),
                                score=float(pt.score),
                                name=str(pt.name or ""),
                            )
                            for pt in (d.points or [])
                        ],
                    )
                    for d in item.detections
                ],
                snapshot_jpeg=item.snapshot_jpeg,
                config_version=item.config_version,
            )


class UnifiedRuntimeServer:
    def __init__(
        self,
        config: RuntimeConfig | None = None,
        stream_source_factory: Callable[[str, str], FrameSource] | None = None,
    ) -> None:
        self.config = config or RuntimeConfig.from_env()
        self.operator_pool = OperatorPool(work_root=self.config.work_dir, device=self.config.device)
        self.stream_pool = StreamPool(source_factory=stream_source_factory)
        self.result_bus = ResultBus(
            max_queue_size=self.config.result_queue_size,
            heartbeat_interval_s=self.config.heartbeat_interval_s,
        )
        self.pipeline_manager = CameraPipelineManager(
            operator_pool=self.operator_pool,
            stream_pool=self.stream_pool,
            result_bus=self.result_bus,
            lease_scan_interval_s=self.config.lease_scan_interval_s,
        )
        self._grpc_server: grpc.Server | None = None
        self._stop_event = threading.Event()

    def start(self) -> str:
        self._grpc_server = grpc.server(
            futures.ThreadPoolExecutor(max_workers=self.config.max_workers),
            interceptors=[TraceIDServerInterceptor()],
        )
        servicer = _RuntimeServicer(
            config=self.config,
            operator_pool=self.operator_pool,
            pipeline_manager=self.pipeline_manager,
            result_bus=self.result_bus,
        )
        runtime_pb2_grpc.add_UnifiedOperatorRuntimeServicer_to_server(servicer, self._grpc_server)
        port = self._grpc_server.add_insecure_port(self.config.listen_addr)
        host = self.config.listen_addr.rsplit(":", 1)[0]
        self._grpc_server.start()
        return f"{host}:{port}"

    def stop(self, grace: float = 3.0) -> None:
        self._stop_event.set()
        self.result_bus.close()
        self.pipeline_manager.stop_all()
        self.stream_pool.release_all()
        self.operator_pool.unload_all()
        if self._grpc_server is not None:
            self._grpc_server.stop(grace).wait()
            self._grpc_server = None

    def serve_forever(self) -> None:
        bound = self.start()
        logger.info("UnifiedOperatorRuntime listening on %s", bound)

        def _handle(signum, frame):
            self._stop_event.set()

        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                signal.signal(sig, _handle)
            except Exception:
                pass
        try:
            while not self._stop_event.wait(0.5):
                pass
        finally:
            self.stop()
