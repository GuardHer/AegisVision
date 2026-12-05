# AegisVision Unified Persistent Operator Runtime (CPU / base image)
# Multi-stage Cython build: production image contains native .so extensions with zero business .py source.
ARG DOCKER_REGISTRY_MIRROR=
ARG BASE_IMAGE=${DOCKER_REGISTRY_MIRROR}python:3.11-slim

# --- Stage 1: Cython native .so compiler ---
FROM ${BASE_IMAGE} AS builder

ARG APT_MIRROR=mirrors.tuna.tsinghua.edu.cn
ARG PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple
ENV PIP_NO_CACHE_DIR=1 \
    PIP_INDEX_URL=${PIP_INDEX_URL}

WORKDIR /build

RUN if [ -n "${APT_MIRROR}" ]; then \
      for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; do \
        [ -f "$f" ] && sed -i -E "s|deb\.debian\.org|${APT_MIRROR}|g; s|security\.debian\.org|${APT_MIRROR}|g" "$f"; \
      done; \
    fi && \
    apt-get update && apt-get install -y --no-install-recommends \
    gcc \
    libc6-dev \
    && rm -rf /var/lib/apt/lists/* && \
    pip install --upgrade pip cython setuptools

COPY aegis_runtime ./aegis_runtime
COPY scripts/build_cython.py ./scripts/build_cython.py
RUN python scripts/build_cython.py

# --- Stage 2: Clean runtime image (no gcc, no cython, no .py business source) ---
FROM ${BASE_IMAGE}

ARG APT_MIRROR=mirrors.tuna.tsinghua.edu.cn
ARG PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_INDEX_URL=${PIP_INDEX_URL} \
    PYTHONPATH=/app/unified-runtime \
    AEGIS_RUNTIME_ADDR=0.0.0.0:50051 \
    AEGIS_RUNTIME_DEVICE=cpu \
    AEGIS_RUNTIME_WORK_DIR=/var/lib/aegis/runtime-work

WORKDIR /app/unified-runtime

# OpenCV headless runtime libs (minimal, offline-friendly once baked)
RUN if [ -n "${APT_MIRROR}" ]; then \
      for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; do \
        [ -f "$f" ] && sed -i -E "s|deb\.debian\.org|${APT_MIRROR}|g; s|security\.debian\.org|${APT_MIRROR}|g" "$f"; \
      done; \
    fi && \
    apt-get update && apt-get install -y --no-install-recommends \
    libglib2.0-0 \
    libgl1 \
    && rm -rf /var/lib/apt/lists/*

COPY requirements-base.txt ./
RUN pip install --upgrade pip && pip install -r requirements-base.txt

COPY --from=builder /build/aegis_runtime ./aegis_runtime

ARG AEGIS_VERSION=0.1.0
ENV AEGIS_RUNTIME_VERSION=${AEGIS_VERSION}
LABEL org.opencontainers.image.title="AegisVision Unified Operator Runtime (CPU)" \
      org.opencontainers.image.version="${AEGIS_VERSION}"

EXPOSE 50051

# Runs the persistent Unified Operator Runtime gRPC server configured via AEGIS_RUNTIME_* env vars.
ENTRYPOINT ["python", "-m", "aegis_runtime"]
