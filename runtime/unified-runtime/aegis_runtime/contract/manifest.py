"""算子包清单 (operator.yaml)、参数自描述 (params_schema) 与归档安全校验。"""

from __future__ import annotations

import hashlib
import os
import platform
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import zipfile
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import yaml

ALLOWED_ROLES = frozenset({"base_ai", "task_ai", "logic"})
ALLOWED_ARCHS = frozenset({"amd64", "arm64", "any"})
ALLOWED_ACCELERATORS = frozenset({"nvidia_cuda", "cpu", "ascend_npu", "rknn", "any"})
ALLOWED_PORT_TYPES = frozenset(
    {"image", "detections", "keypoints", "regions", "attributes", "metrics"}
)
ALLOWED_PARAM_TYPES = frozenset(
    {"number", "integer", "boolean", "string", "select", "multi_select"}
)
ALLOWED_MERGE_STRATEGIES = frozenset({"min", "max", "or", "first", "override"})

_KEY_RE = re.compile(r"^[a-z][a-z0-9_]{1,48}$")
_ENTRYPOINT_RE = re.compile(r"^[a-zA-Z_][a-zA-Z0-9_.]*:[a-zA-Z_][a-zA-Z0-9_]*$")
_EXCLUDED_PACK_DIRS = frozenset({"tests", "__pycache__", ".pytest_cache", ".git", ".mypy_cache"})
_EXCLUDED_PACK_SUFFIXES = (".pyc", ".pyo", ".DS_Store")

DEFAULT_MAX_EXTRACT_BYTES = 2 * 1024 * 1024 * 1024  # 2 GiB


@dataclass(frozen=True)
class ResourceSpec:
    base_vram_mb: int = 0
    per_stream_vram_mb: int = 0
    base_ram_mb: int = 128


@dataclass(frozen=True)
class PortSpec:
    name: str
    type: str
    required: bool = True
    filter_labels: tuple[str, ...] = ()
    labels: tuple[str, ...] = ()


@dataclass(frozen=True)
class IOSpec:
    inputs: tuple[PortSpec, ...] = ()
    outputs: tuple[PortSpec, ...] = ()


@dataclass(frozen=True)
class DependencySpec:
    operator_key: str
    from_port: str = "detections"
    to_port: str = "detections"
    filter_labels: tuple[str, ...] = ()


@dataclass(frozen=True)
class ParamOption:
    label: str
    value: Any
    label_en: str = ""


@dataclass(frozen=True)
class ParamSpec:
    key: str
    label: str
    type: str
    default: Any
    label_en: str = ""
    description: str = ""
    min: float | None = None
    max: float | None = None
    step: float | None = None
    unit: str = ""
    options: tuple[ParamOption, ...] = ()
    merge_strategy: str = "override"


@dataclass(frozen=True)
class OperatorManifest:
    schema_version: str
    operator_key: str
    version: str
    role: str
    name: str
    entrypoint: str
    description: str = ""
    category: str = ""
    arch: str = "any"
    accelerator: str = "any"
    runtime_api_version: str = "1.0"
    resources: ResourceSpec = field(default_factory=ResourceSpec)
    io_spec: IOSpec = field(default_factory=IOSpec)
    depends_on: tuple[DependencySpec, ...] = ()
    params_schema: tuple[ParamSpec, ...] = ()

    def default_params(self) -> dict[str, Any]:
        return {p.key: p.default for p in self.params_schema}

    def supported_labels(self) -> tuple[str, ...]:
        seen: list[str] = []
        for out in self.io_spec.outputs:
            for lbl in out.labels:
                if lbl and lbl not in seen:
                    seen.append(lbl)
        return tuple(seen)

    def entrypoint_stem(self) -> str:
        mod_path, _ = self.entrypoint.split(":", 1)
        return mod_path.replace(".", "/")

    def entrypoint_rel_path(self) -> str:
        return self.entrypoint_stem() + ".py"

    def has_entrypoint_file(self, file_set: set[str]) -> bool:
        stem = self.entrypoint_stem()
        for exact in (f"{stem}.so", f"{stem}.pyd", f"{stem}.pyc", f"{stem}.py"):
            if exact in file_set:
                return True
        cpython_prefix = f"{stem}.cpython-"
        return any(
            f.startswith(cpython_prefix) and (f.endswith(".so") or f.endswith(".pyd"))
            for f in file_set
        )


def _validate_param_spec(p: ParamSpec) -> None:
    if not _KEY_RE.match(p.key):
        raise ValueError(f"invalid param key {p.key!r}: must match {_KEY_RE.pattern}")
    if not p.label.strip():
        raise ValueError(f"param {p.key!r} must define a non-empty label")
    if p.type not in ALLOWED_PARAM_TYPES:
        raise ValueError(f"param {p.key!r} has invalid type {p.type!r}")
    if p.merge_strategy not in ALLOWED_MERGE_STRATEGIES:
        raise ValueError(
            f"param {p.key!r} has invalid merge_strategy {p.merge_strategy!r}"
        )

    if p.type == "number":
        if isinstance(p.default, bool) or not isinstance(p.default, (int, float)):
            raise ValueError(f"param {p.key!r} default must be a number")
        val = float(p.default)
        if p.min is not None and val < p.min:
            raise ValueError(f"param {p.key!r} default {val} < min {p.min}")
        if p.max is not None and val > p.max:
            raise ValueError(f"param {p.key!r} default {val} > max {p.max}")
    elif p.type == "integer":
        if isinstance(p.default, bool) or not isinstance(p.default, int):
            raise ValueError(f"param {p.key!r} default must be an integer")
        if p.min is not None and p.default < p.min:
            raise ValueError(f"param {p.key!r} default {p.default} < min {p.min}")
        if p.max is not None and p.default > p.max:
            raise ValueError(f"param {p.key!r} default {p.default} > max {p.max}")
    elif p.type == "boolean":
        if not isinstance(p.default, bool):
            raise ValueError(f"param {p.key!r} default must be boolean")
    elif p.type == "string":
        if not isinstance(p.default, str):
            raise ValueError(f"param {p.key!r} default must be string")
    elif p.type == "select":
        allowed = [o.value for o in p.options]
        if not allowed:
            raise ValueError(f"select param {p.key!r} requires non-empty options")
        if p.default not in allowed:
            raise ValueError(f"select param {p.key!r} default {p.default!r} not in options")
    elif p.type == "multi_select":
        allowed = {o.value for o in p.options}
        if not isinstance(p.default, list):
            raise ValueError(f"multi_select param {p.key!r} default must be a list")
        if allowed and any(item not in allowed for item in p.default):
            raise ValueError(f"multi_select param {p.key!r} default contains unknown option")


def parse_manifest_dict(raw: dict[str, Any]) -> OperatorManifest:
    if not isinstance(raw, dict):
        raise ValueError("operator.yaml root must be a mapping")

    schema_version = str(raw.get("schema_version") or "1.0").strip()
    operator_key = str(raw.get("operator_key") or "").strip()
    version = str(raw.get("version") or "").strip()
    role = str(raw.get("role") or "").strip()
    name = str(raw.get("name") or "").strip()
    entrypoint = str(raw.get("entrypoint") or "").strip()
    arch = str(raw.get("arch") or "any").strip()
    accelerator = str(raw.get("accelerator") or "any").strip()
    runtime_api_version = str(raw.get("runtime_api_version") or "1.0").strip()

    if not _KEY_RE.match(operator_key):
        raise ValueError(f"invalid operator_key {operator_key!r}")
    if not version:
        raise ValueError("version is required")
    if role not in ALLOWED_ROLES:
        raise ValueError(f"invalid role {role!r}; allowed: {sorted(ALLOWED_ROLES)}")
    if not name:
        raise ValueError("name is required")
    if not _ENTRYPOINT_RE.match(entrypoint):
        raise ValueError(f"invalid entrypoint {entrypoint!r}; expected 'module:ClassName'")
    if arch not in ALLOWED_ARCHS:
        raise ValueError(f"invalid arch {arch!r}")
    if accelerator not in ALLOWED_ACCELERATORS:
        raise ValueError(f"invalid accelerator {accelerator!r}")

    res_raw = raw.get("resources") or {}
    resources = ResourceSpec(
        base_vram_mb=int(res_raw.get("base_vram_mb", 0)),
        per_stream_vram_mb=int(res_raw.get("per_stream_vram_mb", 0)),
        base_ram_mb=int(res_raw.get("base_ram_mb", 128)),
    )
    if resources.base_vram_mb < 0 or resources.per_stream_vram_mb < 0 or resources.base_ram_mb < 0:
        raise ValueError("resource memory values must be non-negative")

    io_raw = raw.get("io_spec") or {}
    in_ports: list[PortSpec] = []
    seen_in: set[str] = set()
    for item in io_raw.get("inputs") or []:
        pname = str(item.get("name") or "").strip()
        ptype = str(item.get("type") or "").strip()
        if not pname or pname in seen_in:
            raise ValueError(f"duplicate or empty input port name {pname!r}")
        if ptype not in ALLOWED_PORT_TYPES:
            raise ValueError(f"invalid input port type {ptype!r}")
        seen_in.add(pname)
        in_ports.append(
            PortSpec(
                name=pname,
                type=ptype,
                required=bool(item.get("required", True)),
                filter_labels=tuple(str(x) for x in (item.get("filter_labels") or [])),
            )
        )

    out_ports: list[PortSpec] = []
    seen_out: set[str] = set()
    for item in io_raw.get("outputs") or []:
        pname = str(item.get("name") or "").strip()
        ptype = str(item.get("type") or "").strip()
        if not pname or pname in seen_out:
            raise ValueError(f"duplicate or empty output port name {pname!r}")
        if ptype not in ALLOWED_PORT_TYPES:
            raise ValueError(f"invalid output port type {ptype!r}")
        seen_out.add(pname)
        out_ports.append(
            PortSpec(
                name=pname,
                type=ptype,
                required=True,
                labels=tuple(str(x) for x in (item.get("labels") or [])),
            )
        )
    if not out_ports:
        raise ValueError("io_spec.outputs must declare at least one output port")

    deps: list[DependencySpec] = []
    for item in raw.get("depends_on") or []:
        dep_key = str(item.get("operator_key") or "").strip()
        if not _KEY_RE.match(dep_key):
            raise ValueError(f"invalid dependency operator_key {dep_key!r}")
        if dep_key == operator_key:
            raise ValueError(f"operator {operator_key!r} cannot depend on itself")
        deps.append(
            DependencySpec(
                operator_key=dep_key,
                from_port=str(item.get("from_port") or "detections").strip(),
                to_port=str(item.get("to_port") or "detections").strip(),
                filter_labels=tuple(str(x) for x in (item.get("filter_labels") or [])),
            )
        )

    params: list[ParamSpec] = []
    seen_keys: set[str] = set()
    for item in raw.get("params_schema") or []:
        opts = tuple(
            ParamOption(
                label=str(o.get("label") or o.get("value") or ""),
                value=o.get("value"),
                label_en=str(o.get("label_en") or ""),
            )
            for o in (item.get("options") or [])
        )
        spec = ParamSpec(
            key=str(item.get("key") or "").strip(),
            label=str(item.get("label") or "").strip(),
            label_en=str(item.get("label_en") or "").strip(),
            description=str(item.get("description") or "").strip(),
            type=str(item.get("type") or "").strip(),
            default=item.get("default"),
            min=float(item["min"]) if item.get("min") is not None else None,
            max=float(item["max"]) if item.get("max") is not None else None,
            step=float(item["step"]) if item.get("step") is not None else None,
            unit=str(item.get("unit") or "").strip(),
            options=opts,
            merge_strategy=str(item.get("merge_strategy") or "override").strip(),
        )
        if spec.key in seen_keys:
            raise ValueError(f"duplicate param key {spec.key!r}")
        _validate_param_spec(spec)
        seen_keys.add(spec.key)
        params.append(spec)

    return OperatorManifest(
        schema_version=schema_version,
        operator_key=operator_key,
        version=version,
        role=role,
        name=name,
        description=str(raw.get("description") or "").strip(),
        category=str(raw.get("category") or "").strip(),
        arch=arch,
        accelerator=accelerator,
        runtime_api_version=runtime_api_version,
        entrypoint=entrypoint,
        resources=resources,
        io_spec=IOSpec(inputs=tuple(in_ports), outputs=tuple(out_ports)),
        depends_on=tuple(deps),
        params_schema=tuple(params),
    )


def load_manifest(yaml_path: Path) -> OperatorManifest:
    if not yaml_path.is_file():
        raise ValueError(f"missing operator.yaml at {yaml_path}")
    raw = yaml.safe_load(yaml_path.read_text(encoding="utf-8"))
    return parse_manifest_dict(raw)


def resolve_entrypoint_file(pkg_dir: Path, entrypoint: str) -> Path | None:
    """Locate the compiled (.cpython-*.so/.so/.pyd/.pyc) or source (.py) module for an entrypoint."""
    mod_path, _ = entrypoint.split(":", 1)
    rel_parts = mod_path.split(".")
    parent_dir = pkg_dir.joinpath(*rel_parts[:-1]) if len(rel_parts) > 1 else pkg_dir
    mod_name = rel_parts[-1]
    if not parent_dir.is_dir():
        return None

    # Prefer compiled native Cython extensions (.cpython-*.so / .so / .pyd), then .pyc, then .py.
    cpython_so = sorted(parent_dir.glob(f"{mod_name}.cpython-*.so"))
    if cpython_so:
        return cpython_so[0]
    cpython_pyd = sorted(parent_dir.glob(f"{mod_name}.cpython-*.pyd"))
    if cpython_pyd:
        return cpython_pyd[0]
    for suffix in (".so", ".pyd", ".pyc", ".py"):
        candidate = parent_dir / f"{mod_name}{suffix}"
        if candidate.is_file():
            return candidate
    return None


def validate_operator_dir(pkg_dir: Path) -> OperatorManifest:
    if not pkg_dir.is_dir():
        raise ValueError(f"operator directory does not exist: {pkg_dir}")
    manifest = load_manifest(pkg_dir / "operator.yaml")
    entry_file = resolve_entrypoint_file(pkg_dir, manifest.entrypoint)
    if entry_file is None:
        raise ValueError(
            f"entrypoint module for {manifest.entrypoint!r} (.so/.pyc/.py) not found in {pkg_dir}"
        )
    return manifest


def _clean_archive_member_name(name: str) -> str:
    norm = name.replace("\\", "/")
    while norm.startswith("./"):
        norm = norm[2:]
    if not norm or norm.startswith("/"):
        raise ValueError(f"invalid path in archive: {name!r}")
    parts = [p for p in norm.split("/") if p]
    if any(p == ".." for p in parts):
        raise ValueError(f"path traversal detected in archive: {name!r}")
    return "/".join(parts)


DEFAULT_MAX_ARCHIVE_ENTRIES = 10_000
MAX_MANIFEST_BYTES = 2 * 1024 * 1024


def _validate_zip_archive(
    archive_path: Path,
    max_extract_bytes: int,
    max_entries: int,
) -> tuple[set[str], bytes | None]:
    total_size = 0
    file_set: set[str] = set()
    manifest_bytes: bytes | None = None

    with zipfile.ZipFile(archive_path, "r") as zf:
        infos = zf.infolist()
        if len(infos) > max_entries:
            raise ValueError(f"archive entry count exceeds limit {max_entries}")
        for info in infos:
            mode = info.external_attr >> 16
            if stat.S_ISLNK(mode):
                raise ValueError(f"symlink forbidden in zip archive: {info.filename!r}")
            is_dir = info.is_dir() or info.filename.endswith("/")
            if is_dir:
                if info.filename.replace("\\", "/").rstrip("/") in ("", "."):
                    continue
            clean = _clean_archive_member_name(info.filename)
            if is_dir:
                continue
            if info.file_size < 0:
                raise ValueError(f"negative file size in archive: {info.filename!r}")
            total_size += info.file_size
            if total_size > max_extract_bytes:
                raise ValueError(
                    f"archive extracted size {total_size} exceeds limit {max_extract_bytes}"
                )
            file_set.add(clean)
            if clean == "operator.yaml":
                if info.file_size > MAX_MANIFEST_BYTES:
                    raise ValueError(
                        f"operator.yaml size {info.file_size} exceeds limit {MAX_MANIFEST_BYTES}"
                    )
                with zf.open(info, "r") as fh:
                    manifest_bytes = fh.read(MAX_MANIFEST_BYTES + 1)
                    if len(manifest_bytes) > MAX_MANIFEST_BYTES:
                        raise ValueError("operator.yaml exceeds size limit")
    return file_set, manifest_bytes


def validate_archive(
    archive_path: Path,
    max_extract_bytes: int = DEFAULT_MAX_EXTRACT_BYTES,
    max_entries: int = DEFAULT_MAX_ARCHIVE_ENTRIES,
) -> OperatorManifest:
    if not archive_path.is_file():
        raise ValueError(f"archive not found: {archive_path}")

    with archive_path.open("rb") as fh:
        magic = fh.read(2)

    file_set: set[str] = set()
    manifest_bytes: bytes | None = None

    if magic == b"PK":
        file_set, manifest_bytes = _validate_zip_archive(
            archive_path, max_extract_bytes=max_extract_bytes, max_entries=max_entries
        )
    elif magic == b"\x1f\x8b":
        total_size = 0
        entry_count = 0
        with tarfile.open(archive_path, "r:gz") as tf:
            for member in tf:
                entry_count += 1
                if entry_count > max_entries:
                    raise ValueError(f"archive entry count exceeds limit {max_entries}")
                if member.issym() or member.islnk():
                    raise ValueError(f"symlink or hardlink forbidden in archive: {member.name!r}")
                if not (member.isfile() or member.isdir()):
                    raise ValueError(f"unsupported tar entry type for {member.name!r}")
                if member.isdir() and member.name.replace("\\", "/").rstrip("/") in ("", "."):
                    continue
                clean = _clean_archive_member_name(member.name)
                if member.isfile():
                    if member.size < 0:
                        raise ValueError(f"negative file size in archive: {member.name!r}")
                    total_size += member.size
                    if total_size > max_extract_bytes:
                        raise ValueError(
                            f"archive extracted size {total_size} exceeds limit {max_extract_bytes}"
                        )
                    file_set.add(clean)
                    if clean == "operator.yaml":
                        if member.size > MAX_MANIFEST_BYTES:
                            raise ValueError(
                                f"operator.yaml size {member.size} exceeds limit {MAX_MANIFEST_BYTES}"
                            )
                        f = tf.extractfile(member)
                        if f is not None:
                            manifest_bytes = f.read(MAX_MANIFEST_BYTES + 1)
                            if len(manifest_bytes) > MAX_MANIFEST_BYTES:
                                raise ValueError("operator.yaml exceeds size limit")
    else:
        raise ValueError("unsupported operator archive format: expected .tar.gz or .zip")

    if manifest_bytes is None:
        raise ValueError("archive must contain operator.yaml at root")

    raw = yaml.safe_load(manifest_bytes.decode("utf-8"))
    manifest = parse_manifest_dict(raw)

    if not manifest.has_entrypoint_file(file_set):
        raise ValueError(
            f"archive missing entrypoint module for {manifest.entrypoint!r} (expected .so, .pyc, or .py)"
        )
    return manifest


def _detect_target_arch() -> str:
    machine = platform.machine().lower()
    if machine in ("x86_64", "amd64"):
        return "amd64"
    if machine in ("aarch64", "arm64"):
        return "arm64"
    return "any"


def compile_operator_to_so(src_dir: Path, stage_dir: Path) -> Path:
    """Copy an operator directory into stage_dir, compile all business .py files via Cython to .so,
    remove source .py/.c files, and pin arch in operator.yaml if it was 'any'."""
    validate_operator_dir(src_dir)
    if stage_dir.exists():
        shutil.rmtree(stage_dir)

    def _ignore(directory: str, names: list[str]) -> set[str]:
        ignored: set[str] = set()
        for n in names:
            if n in _EXCLUDED_PACK_DIRS or n.endswith(_EXCLUDED_PACK_SUFFIXES):
                ignored.add(n)
        return ignored

    shutil.copytree(src_dir, stage_dir, ignore=_ignore, symlinks=False)

    py_files: list[Path] = []
    for root, dirs, files in os.walk(stage_dir):
        dirs[:] = sorted(d for d in dirs if d not in _EXCLUDED_PACK_DIRS)
        for fname in sorted(files):
            if not fname.endswith(".py"):
                continue
            full = Path(root) / fname
            if fname == "__init__.py":
                # Keep empty __init__.py only for subpackages; strip any code if empty/comment-only.
                continue
            py_files.append(full)

    if py_files:
        setup_script = stage_dir / "_aegis_cython_setup.py"
        rel_sources = [p.relative_to(stage_dir).as_posix() for p in py_files]
        setup_code = (
            "from setuptools import setup\n"
            "from Cython.Build import cythonize\n"
            f"sources = {rel_sources!r}\n"
            "setup(\n"
            "    name='aegis_operator_build',\n"
            "    ext_modules=cythonize(\n"
            "        sources,\n"
            "        compiler_directives={\n"
            "            'language_level': '3',\n"
            "            'always_allow_keywords': True,\n"
            "            'annotation_typing': False,\n"
            "        },\n"
            "        quiet=True,\n"
            "    ),\n"
            ")\n"
        )
        setup_script.write_text(setup_code, encoding="utf-8")
        try:
            proc = subprocess.run(
                [sys.executable, str(setup_script), "build_ext", "--inplace"],
                cwd=str(stage_dir),
                capture_output=True,
                text=True,
                check=False,
            )
            if proc.returncode != 0:
                raise RuntimeError(
                    f"Cython build failed for {src_dir.name}:\n{proc.stdout}\n{proc.stderr}"
                )
        finally:
            setup_script.unlink(missing_ok=True)
            build_dir = stage_dir / "build"
            if build_dir.exists():
                shutil.rmtree(build_dir, ignore_errors=True)

        for py_path in py_files:
            py_path.unlink(missing_ok=True)
            py_path.with_suffix(".c").unlink(missing_ok=True)

    # Pin arch in operator.yaml if it was 'any', since compiled .so binaries are arch-specific.
    yaml_path = stage_dir / "operator.yaml"
    raw = yaml.safe_load(yaml_path.read_text(encoding="utf-8"))
    if isinstance(raw, dict) and str(raw.get("arch") or "any").strip() == "any":
        detected = _detect_target_arch()
        if detected != "any":
            raw["arch"] = detected
            yaml_path.write_text(
                yaml.safe_dump(raw, sort_keys=False, allow_unicode=True),
                encoding="utf-8",
            )

    return stage_dir


def pack_operator(src_dir: Path, out_file: Path, *, compile_so: bool = False) -> tuple[Path, str]:
    validate_operator_dir(src_dir)
    out_file.parent.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix="aegis_op_pack_") as tmp:
        pack_root = src_dir
        if compile_so:
            pack_root = compile_operator_to_so(src_dir, Path(tmp) / "stage")

        is_zip = out_file.suffix.lower() == ".zip"
        if is_zip:
            with zipfile.ZipFile(out_file, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                for root, dirs, files in os.walk(pack_root):
                    dirs[:] = sorted(d for d in dirs if d not in _EXCLUDED_PACK_DIRS)
                    for fname in sorted(files):
                        if fname.endswith(_EXCLUDED_PACK_SUFFIXES):
                            continue
                        full = Path(root) / fname
                        if full.is_symlink():
                            raise ValueError(f"cannot pack symlink: {full}")
                        arcname = full.relative_to(pack_root).as_posix()
                        zf.write(full, arcname=arcname)
        else:
            with tarfile.open(out_file, "w:gz") as tf:
                for root, dirs, files in os.walk(pack_root):
                    dirs[:] = sorted(d for d in dirs if d not in _EXCLUDED_PACK_DIRS)
                    for fname in sorted(files):
                        if fname.endswith(_EXCLUDED_PACK_SUFFIXES):
                            continue
                        full = Path(root) / fname
                        if full.is_symlink():
                            raise ValueError(f"cannot pack symlink: {full}")
                        arcname = full.relative_to(pack_root).as_posix()
                        tf.add(full, arcname=arcname, recursive=False)

    h = hashlib.sha256()
    with out_file.open("rb") as fh:
        for chunk in iter(lambda: fh.read(65536), b""):
            h.update(chunk)
    return out_file, h.hexdigest()
