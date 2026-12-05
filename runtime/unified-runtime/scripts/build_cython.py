#!/usr/bin/env python3
"""Compile aegis_runtime business .py modules into native Cython .so extensions and strip source .py files.

Used during multi-stage Docker builds (Dockerfile / Dockerfile.gpu) so production runtime images
contain zero Python business source code.
"""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PKG_DIR = ROOT / "aegis_runtime"

# Files that must remain as tiny Python shims for package discovery / `python -m aegis_runtime`.
KEEP_AS_SHIM = {"__init__.py", "__main__.py"}


def collect_py_sources(pkg_dir: Path) -> list[Path]:
    sources: list[Path] = []
    for root, dirs, files in os.walk(pkg_dir):
        dirs[:] = sorted(d for d in dirs if d not in ("__pycache__", ".pytest_cache", "build"))
        for fname in sorted(files):
            if not fname.endswith(".py"):
                continue
            if fname in KEEP_AS_SHIM:
                continue
            sources.append(Path(root) / fname)
    return sources


def main() -> int:
    sources = collect_py_sources(PKG_DIR)
    if not sources:
        print("No .py files found to compile under aegis_runtime/", file=sys.stderr)
        return 1

    rel_sources = [p.relative_to(ROOT).as_posix() for p in sources]
    print(f"Compiling {len(rel_sources)} aegis_runtime modules via Cython...")

    setup_path = ROOT / "_cython_runtime_setup.py"
    setup_path.write_text(
        "from setuptools import setup\n"
        "from Cython.Build import cythonize\n"
        f"sources = {rel_sources!r}\n"
        "setup(\n"
        "    name='aegis_runtime_cython',\n"
        "    ext_modules=cythonize(\n"
        "        sources,\n"
        "        nthreads=max(1, __import__('os').cpu_count() or 1),\n"
        "        compiler_directives={\n"
        "            'language_level': '3',\n"
        "            'always_allow_keywords': True,\n"
        "            'annotation_typing': False,\n"
        "        },\n"
        "        quiet=True,\n"
        "    ),\n"
        ")\n",
        encoding="utf-8",
    )

    try:
        proc = subprocess.run(
            [sys.executable, str(setup_path), "build_ext", "--inplace"],
            cwd=str(ROOT),
            check=False,
        )
        if proc.returncode != 0:
            return proc.returncode
    finally:
        setup_path.unlink(missing_ok=True)
        shutil.rmtree(ROOT / "build", ignore_errors=True)

    # Strip all compiled .py sources and intermediate .c files.
    for py_file in sources:
        py_file.unlink(missing_ok=True)
        py_file.with_suffix(".c").unlink(missing_ok=True)

    # Verify compiled .so files exist and no business .py files remain.
    so_files = list(PKG_DIR.rglob("*.so"))
    remaining_business_py = collect_py_sources(PKG_DIR)
    print(f"Cython build complete: {len(so_files)} .so modules generated, {len(remaining_business_py)} business .py remaining.")
    if remaining_business_py:
        print(f"ERROR: unexpected remaining .py files: {remaining_business_py}", file=sys.stderr)
        return 1
    if len(so_files) < len(sources):
        print(f"ERROR: expected at least {len(sources)} .so files, got {len(so_files)}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
