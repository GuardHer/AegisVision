# AegisVision Unified Persistent Operator Runtime (CPU / base image)
# For NVIDIA GPU deployments, override BASE_IMAGE with a CUDA/TensorRT Python 3.11 image
# and replace onnxruntime with onnxruntime-gpu.
ARG BASE_IMAGE=python:3.11-slim
FROM ${BASE_IMAGE}

ARG AEGIS_VERSION=0.1.0
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    AEGIS_RUNTIME_VERSION=${AEGIS_VERSION} \
    AEGIS_RUNTIME_ADDR=0.0.0.0:50051 \
    AEGIS_RUNTIME_DEVICE=cpu \
    AEGIS_RUNTIME_WORK_DIR=/var/lib/aegis/runtime-work

WORKDIR /app/unified-runtime

# OpenCV headless runtime libs (minimal, offline-friendly once baked)
RUN apt-get update && apt-get install -y --no-install-recommends \
    libglib2.0-0 \
    libgl1 \
    && rm -rf /var/lib/apt/lists/*

COPY requirements-base.txt pyproject.toml ./
RUN pip install --upgrade pip && pip install -r requirements-base.txt

COPY aegis_runtime ./aegis_runtime
RUN pip install --no-deps .

EXPOSE 50051

# Runs the persistent Unified Operator Runtime gRPC server configured via AEGIS_RUNTIME_* env vars.
ENTRYPOINT ["python", "-m", "aegis_runtime"]
