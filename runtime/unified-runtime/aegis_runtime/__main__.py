"""python -m aegis_runtime 启动统一常驻算子 Runtime 服务。"""

from __future__ import annotations

import logging

from aegis_runtime.core.server import UnifiedRuntimeServer


def main() -> None:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s [%(name)s] %(message)s",
    )
    UnifiedRuntimeServer().serve_forever()


if __name__ == "__main__":
    main()
