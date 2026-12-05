"""Structured JSON logging and gRPC trace_id propagation for Unified Operator Runtime."""

from __future__ import annotations

import contextvars
import json
import logging
import os
import re
import sys
from datetime import datetime, timezone
from typing import Any, Callable

import grpc

trace_id_var: contextvars.ContextVar[str] = contextvars.ContextVar("trace_id", default="")

_VALID_TRACE_ID_RE = re.compile(r"^[A-Za-z0-9._-]{8,64}$")


def sanitize_trace_id(raw: str | None) -> str:
    if not raw:
        return ""
    cleaned = raw.strip()
    if not _VALID_TRACE_ID_RE.match(cleaned):
        return ""
    return cleaned


class JsonLogFormatter(logging.Formatter):
    """Formats Python log records as single-line JSON aligned with Go slog output."""

    def __init__(self, service: str = "aegis-runtime") -> None:
        super().__init__()
        self._service = service

    def format(self, record: logging.LogRecord) -> str:
        ts = datetime.fromtimestamp(record.created, tz=timezone.utc).isoformat()
        payload: dict[str, Any] = {
            "time": ts,
            "level": record.levelname,
            "service": self._service,
            "logger": record.name,
            "msg": record.getMessage(),
        }
        tid = trace_id_var.get()
        if tid:
            payload["trace_id"] = tid
        if record.exc_info:
            payload["err"] = self.formatException(record.exc_info)
        return json.dumps(payload, ensure_ascii=False)


def configure_logging(
    fmt: str | None = None,
    level: str | None = None,
    service: str = "aegis-runtime",
) -> None:
    resolved_fmt = (fmt or os.environ.get("AEGIS_LOG_FORMAT", "json")).strip().lower()
    resolved_level = (level or os.environ.get("AEGIS_LOG_LEVEL", "INFO")).strip().upper()
    numeric_level = getattr(logging, resolved_level, logging.INFO)

    handler = logging.StreamHandler(sys.stdout)
    if resolved_fmt == "text":
        handler.setFormatter(
            logging.Formatter("%(asctime)s %(levelname)s [%(name)s] %(message)s")
        )
    else:
        handler.setFormatter(JsonLogFormatter(service=service))

    root = logging.getLogger()
    root.handlers.clear()
    root.addHandler(handler)
    root.setLevel(numeric_level)


class TraceIDServerInterceptor(grpc.ServerInterceptor):
    """Extracts x-trace-id from incoming gRPC metadata and binds it to trace_id_var."""

    def intercept_service(
        self,
        continuation: Callable[[grpc.HandlerCallDetails], grpc.RpcMethodHandler | None],
        handler_call_details: grpc.HandlerCallDetails,
    ) -> grpc.RpcMethodHandler | None:
        handler = continuation(handler_call_details)
        if handler is None:
            return None

        tid = ""
        for key, value in handler_call_details.invocation_metadata or ():
            if key.lower() == "x-trace-id":
                tid = sanitize_trace_id(str(value))
                break

        if not tid:
            return handler

        if handler.unary_unary:
            orig = handler.unary_unary

            def _wrapped_uu(request: Any, context: grpc.ServicerContext) -> Any:
                tok = trace_id_var.set(tid)
                try:
                    return orig(request, context)
                finally:
                    trace_id_var.reset(tok)

            return grpc.unary_unary_rpc_method_handler(
                _wrapped_uu,
                request_deserializer=handler.request_deserializer,
                response_serializer=handler.response_serializer,
            )

        if handler.unary_stream:
            orig_us = handler.unary_stream

            def _wrapped_us(request: Any, context: grpc.ServicerContext) -> Any:
                tok = trace_id_var.set(tid)
                try:
                    yield from orig_us(request, context)
                finally:
                    trace_id_var.reset(tok)

            return grpc.unary_stream_rpc_method_handler(
                _wrapped_us,
                request_deserializer=handler.request_deserializer,
                response_serializer=handler.response_serializer,
            )

        return handler
