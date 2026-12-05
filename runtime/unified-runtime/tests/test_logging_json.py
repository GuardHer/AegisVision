import json
import logging

from aegis_runtime.core.logging_json import JsonLogFormatter, trace_id_var


def test_json_log_formatter_emits_structured_fields():
    formatter = JsonLogFormatter(service="aegis-runtime")
    record = logging.LogRecord(
        name="aegis_runtime.core.server",
        level=logging.INFO,
        pathname=__file__,
        lineno=10,
        msg="loaded operator %s",
        args=("person_det",),
        exc_info=None,
    )
    payload = json.loads(formatter.format(record))
    assert payload["service"] == "aegis-runtime"
    assert payload["level"] == "INFO"
    assert payload["logger"] == "aegis_runtime.core.server"
    assert payload["msg"] == "loaded operator person_det"
    assert "time" in payload
    assert "trace_id" not in payload


def test_json_log_formatter_includes_trace_id_and_exception():
    formatter = JsonLogFormatter(service="aegis-runtime")
    token = trace_id_var.set("01939b00-1234-7abc-8def-0123456789ab")
    try:
        try:
            raise ValueError("bad tensor shape")
        except ValueError:
            import sys

            record = logging.LogRecord(
                name="aegis_runtime.infer",
                level=logging.ERROR,
                pathname=__file__,
                lineno=30,
                msg="inference failed",
                args=(),
                exc_info=sys.exc_info(),
            )
            payload = json.loads(formatter.format(record))
    finally:
        trace_id_var.reset(token)

    assert payload["trace_id"] == "01939b00-1234-7abc-8def-0123456789ab"
    assert payload["level"] == "ERROR"
    assert "bad tensor shape" in payload["err"]
