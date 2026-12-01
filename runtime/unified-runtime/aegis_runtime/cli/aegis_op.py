"""aegis-op CLI: validate and pack AegisVision operator packages (.aegisop.tar.gz / .zip)."""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

from aegis_runtime.contract.manifest import (
    pack_operator,
    validate_archive,
    validate_operator_dir,
)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="aegis-op",
        description="Validate and pack AegisVision operator packages (.aegisop.tar.gz or .zip).",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_val = sub.add_parser("validate", help="Validate an operator directory or .aegisop.tar.gz / .zip archive")
    p_val.add_argument("target", type=Path, help="Operator directory or .aegisop.tar.gz / .zip path")

    p_pack = sub.add_parser("pack", help="Pack an operator directory into .aegisop.tar.gz or .zip")
    p_pack.add_argument("src_dir", type=Path, help="Operator source directory")
    p_pack.add_argument("-o", "--output", type=Path, required=True, help="Output archive file path")

    args = parser.parse_args(argv)
    try:
        if args.command == "validate":
            target: Path = args.target
            manifest = (
                validate_operator_dir(target)
                if target.is_dir()
                else validate_archive(target)
            )
            print(
                f"OK: {manifest.operator_key}@{manifest.version} "
                f"role={manifest.role} arch={manifest.arch}/{manifest.accelerator} "
                f"params={len(manifest.params_schema)}"
            )
            return 0
        if args.command == "pack":
            out_path, sha = pack_operator(args.src_dir, args.output)
            print(f"PACKED: {out_path} sha256={sha}")
            return 0
    except Exception as exc:  # noqa: BLE001
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
