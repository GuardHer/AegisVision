"""python -m aegis_runtime 启动统一常驻算子 Runtime 服务。"""

from __future__ import annotations

from aegis_runtime.core.logging_json import configure_logging
from aegis_runtime.core.server import UnifiedRuntimeServer


def main() -> None:
    configure_logging()
    UnifiedRuntimeServer().serve_forever()


if __name__ == "__main__":
    main()
