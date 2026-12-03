#!/usr/bin/env bash
# Build and package a compute-node offline bundle (aegis-agent + aegis-runtime):
#   aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz
#
# Usage:
#   ./deploy/scripts/pack-agent.sh [--version 0.1.0] [--gpu] [--out-dir ./dist-upgrade]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

VERSION="$(tr -d ' \r\n' < "${REPO_ROOT}/VERSION" 2>/dev/null || echo "0.1.0")"
OUT_DIR="${REPO_ROOT}/dist-upgrade"
VARIANT="cpu"
GOPROXY_VAL="${GOPROXY:-https://goproxy.cn,direct}"
PIP_INDEX_URL_VAL="${PIP_INDEX_URL:-https://pypi.tuna.tsinghua.edu.cn/simple}"
ALPINE_MIRROR_VAL="${ALPINE_MIRROR:-mirrors.aliyun.com}"
APT_MIRROR_VAL="${APT_MIRROR:-mirrors.tuna.tsinghua.edu.cn}"
DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR-docker.1ms.run}"
if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" && "${DOCKER_REGISTRY_MIRROR_VAL}" != */ ]]; then
  DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR_VAL}/"
fi

ensure_image() {
  local img="$1"
  if docker image inspect "${img}" >/dev/null 2>&1; then
    return 0
  fi
  if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" ]]; then
    echo "  -> Pre-pulling ${DOCKER_REGISTRY_MIRROR_VAL}${img} as ${img}"
    if docker pull "${DOCKER_REGISTRY_MIRROR_VAL}${img}"; then
      docker tag "${DOCKER_REGISTRY_MIRROR_VAL}${img}" "${img}"
      return 0
    fi
    echo "  -> Mirror pull failed for ${img}, falling back to default registry"
  fi
  docker pull "${img}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      VERSION="$2"
      shift 2
      ;;
    --gpu)
      VARIANT="gpu"
      shift
      ;;
    --cpu)
      VARIANT="cpu"
      shift
      ;;
    --out-dir)
      OUT_DIR="$2"
      shift 2
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

GIT_COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo "dev")"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

AGENT_TAG="aegisvision/aegis-agent:${VERSION}"
if [[ "${VARIANT}" == "gpu" ]]; then
  RUNTIME_DOCKERFILE="${REPO_ROOT}/runtime/unified-runtime/Dockerfile.gpu"
  RUNTIME_TAG="aegisvision/aegis-runtime:${VERSION}-gpu"
else
  RUNTIME_DOCKERFILE="${REPO_ROOT}/runtime/unified-runtime/Dockerfile"
  RUNTIME_TAG="aegisvision/aegis-runtime:${VERSION}"
fi

mkdir -p "${OUT_DIR}"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

echo "=== [1/3] Building ${AGENT_TAG} (commit=${GIT_COMMIT}) ==="
ensure_image "golang:1.26-alpine"
ensure_image "alpine:3.21"
docker build \
  -f "${REPO_ROOT}/deploy/agent/Dockerfile.agent" \
  --build-arg "AEGIS_VERSION=${VERSION}" \
  --build-arg "GIT_COMMIT=${GIT_COMMIT}" \
  --build-arg "BUILD_TIME=${BUILD_TIME}" \
  --build-arg "GOPROXY=${GOPROXY_VAL}" \
  --build-arg "ALPINE_MIRROR=${ALPINE_MIRROR_VAL}" \
  -t "${AGENT_TAG}" \
  "${REPO_ROOT}"

echo "=== [2/3] Building ${RUNTIME_TAG} (${VARIANT}) ==="
if [[ "${VARIANT}" == "gpu" ]]; then
  ensure_image "pytorch/pytorch:2.5.1-cuda12.4-cudnn9-runtime"
else
  ensure_image "python:3.11-slim"
fi
docker build \
  -f "${RUNTIME_DOCKERFILE}" \
  --build-arg "AEGIS_VERSION=${VERSION}" \
  --build-arg "PIP_INDEX_URL=${PIP_INDEX_URL_VAL}" \
  --build-arg "APT_MIRROR=${APT_MIRROR_VAL}" \
  -t "${RUNTIME_TAG}" \
  "${REPO_ROOT}/runtime/unified-runtime"

echo "=== [3/3] Exporting agent-images.tar.gz & manifest ==="
docker save "${AGENT_TAG}" "${RUNTIME_TAG}" | gzip -c > "${WORK_DIR}/agent-images.tar.gz"
IMG_SHA="$(sha256sum "${WORK_DIR}/agent-images.tar.gz" | awk '{print $1}')"

cat > "${WORK_DIR}/manifest.json" <<EOF
{
  "bundle_type": "compute-node",
  "version": "${VERSION}",
  "variant": "${VARIANT}",
  "git_commit": "${GIT_COMMIT}",
  "build_time": "${BUILD_TIME}",
  "images": [
    "${AGENT_TAG}",
    "${RUNTIME_TAG}"
  ],
  "sha256": {
    "agent-images.tar.gz": "${IMG_SHA}"
  }
}
EOF

BUNDLE_PATH="${OUT_DIR}/aegisvision-agent-${VERSION}-${VARIANT}.tar.gz"
tar -czf "${BUNDLE_PATH}" -C "${WORK_DIR}" manifest.json agent-images.tar.gz

echo "=== Done ==="
ls -lh "${BUNDLE_PATH}"
echo "On the target compute node, load images and start with:"
echo "  tar -xOzf ${BUNDLE_PATH} agent-images.tar.gz | docker load"
echo "  AEGIS_VERSION=${VERSION} docker compose -f deploy/agent/docker-compose.yml up -d"
