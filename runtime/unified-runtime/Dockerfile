# AegisVision Unified Persistent Operator Runtime (CPU / base image)
# For NVIDIA GPU deployments, override BASE_IMAGE with a CUDA/TensorRT Python 3.11 image
# and replace onnxruntime with onnxruntime-gpu.
ARG BASE_IMAGE=python:3.11-slim
FROM ${BASE_IMAGE}

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1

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

# Default entrypoint runs the persistent Unified Operator Runtime gRPC server.
# Override args with --listen / --device / --total-vram-mb / --cache-dir as needed.
ENTRYPOINT ["python", "-m", "aegis_runtime.server.main"]
CMD ["--listen", "0.0.0.0:50051", "--device", "cpu", "--total-vram-mb", "4096"]
