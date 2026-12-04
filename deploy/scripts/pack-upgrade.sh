#!/usr/bin/env bash
# Build and package a lightweight, air-gapped AegisVision upgrade bundle:
#   aegisvision-<VERSION>-upgrade.tar.gz
# Contains ONLY:
#   - manifest.json      (version, git_commit, build_time, sha256 checksums)
#   - web-dist.tar.gz    (frontend static dist/ including version.json)
#   - images.tar.gz      (the 5 pure Go platform service images, ~35-50MB compressed)
#
# Infrastructure images (Postgres, Redis, RabbitMQ, MinIO, MediaMTX, Nginx) are NOT
# included so incremental intranet upgrades stay fast and never restart media streams.
#
# Usage:
#   ./deploy/scripts/pack-upgrade.sh [--version 0.1.0] [--out-dir ./dist-upgrade]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

VERSION="$(tr -d ' \r\n' < "${REPO_ROOT}/VERSION" 2>/dev/null || echo "0.1.0")"
OUT_DIR="${REPO_ROOT}/dist-upgrade"
BIN_DIR=""
GOPROXY_VAL="${GOPROXY:-https://goproxy.cn,direct}"
NPM_REGISTRY_VAL="${NPM_REGISTRY:-https://registry.npmmirror.com}"
ALPINE_MIRROR_VAL="${ALPINE_MIRROR:-mirrors.aliyun.com}"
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
    --out-dir)
      OUT_DIR="$2"
      shift 2
      ;;
    --bin-dir)
      BIN_DIR="$2"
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
SERVICES=(aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher)

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
mkdir -p "${OUT_DIR}"

echo "=== [1/4] Building 5 Go service images (v${VERSION}, commit=${GIT_COMMIT}) ==="
ensure_image "golang:1.26-alpine"
ensure_image "alpine:3.21"
IMAGE_TAGS=()
for svc in "${SERVICES[@]}"; do
  TAG="aegisvision/${svc}:${VERSION}"
  EXTRA_ARGS=()
  if [[ "${svc}" == "aegis-dispatcher" ]]; then
    EXTRA_ARGS+=(--build-arg INSTALL_FFMPEG=true)
  fi
  echo "  -> Building ${TAG}"
  docker build \
    -f "${REPO_ROOT}/deploy/docker/Dockerfile.go" \
    --build-arg "SERVICE=${svc}" \
    --build-arg "AEGIS_VERSION=${VERSION}" \
    --build-arg "GIT_COMMIT=${GIT_COMMIT}" \
    --build-arg "BUILD_TIME=${BUILD_TIME}" \
    --build-arg "GOPROXY=${GOPROXY_VAL}" \
    --build-arg "ALPINE_MIRROR=${ALPINE_MIRROR_VAL}" \
    "${EXTRA_ARGS[@]}" \
    -t "${TAG}" \
    "${REPO_ROOT}"
  IMAGE_TAGS+=("${TAG}")
done

echo "=== [2/4] Exporting Go service images to images.tar.gz ==="
docker save "${IMAGE_TAGS[@]}" | gzip -c > "${WORK_DIR}/images.tar.gz"

echo "=== [3/4] Building frontend dist/ (v${VERSION}) ==="
ensure_image "node:22-alpine"
WEB_BUILDER_TAG="aegisvision/web-builder:${VERSION}"
docker build \
  -f "${REPO_ROOT}/deploy/docker/Dockerfile.nginx" \
  --target builder \
  --build-arg "AEGIS_VERSION=${VERSION}" \
  --build-arg "GIT_COMMIT=${GIT_COMMIT}" \
  --build-arg "BUILD_TIME=${BUILD_TIME}" \
  --build-arg "NPM_REGISTRY=${NPM_REGISTRY_VAL}" \
  -t "${WEB_BUILDER_TAG}" \
  "${REPO_ROOT}"

CID="$(docker create "${WEB_BUILDER_TAG}")"
mkdir -p "${WORK_DIR}/web-dist"
docker cp "${CID}:/src/web/dist/." "${WORK_DIR}/web-dist/"
docker rm -f "${CID}" >/dev/null
docker rmi -f "${WEB_BUILDER_TAG}" >/dev/null || true

tar -czf "${WORK_DIR}/web-dist.tar.gz" -C "${WORK_DIR}/web-dist" .
rm -rf "${WORK_DIR}/web-dist"

echo "=== [4/4] Generating manifest.json & final upgrade archive ==="
IMAGES_SHA="$(sha256sum "${WORK_DIR}/images.tar.gz" | awk '{print $1}')"
WEB_SHA="$(sha256sum "${WORK_DIR}/web-dist.tar.gz" | awk '{print $1}')"

cat > "${WORK_DIR}/manifest.json" <<EOF
{
  "version": "${VERSION}",
  "web_version": "${VERSION}",
  "api_version": "${VERSION}",
  "git_commit": "${GIT_COMMIT}",
  "build_time": "${BUILD_TIME}",
  "services": [
    "aegis-api",
    "aegis-scheduler",
    "aegis-ingest",
    "aegis-ws",
    "aegis-dispatcher"
  ],
  "sha256": {
    "images.tar.gz": "${IMAGES_SHA}",
    "web-dist.tar.gz": "${WEB_SHA}"
  }
}
EOF

mkdir -p "${WORK_DIR}/deploy/swarm"
cp -f "${REPO_ROOT}/deploy/swarm/stack.app.yml" "${REPO_ROOT}/deploy/swarm/stack.ha.yml" "${REPO_ROOT}/deploy/swarm/stack.infra.yml" "${WORK_DIR}/deploy/swarm/"
EXTRA_TAR_ITEMS=(deploy)
if [[ -n "${BIN_DIR}" && -f "${BIN_DIR}/aegis-updater" ]]; then
  mkdir -p "${WORK_DIR}/bin"
  cp -f "${BIN_DIR}/aegis-updater" "${WORK_DIR}/bin/aegis-updater"
  if [[ -f "${BIN_DIR}/aegisctl" ]]; then
    cp -f "${BIN_DIR}/aegisctl" "${WORK_DIR}/bin/aegisctl"
  fi
  EXTRA_TAR_ITEMS+=(bin)
fi

BUNDLE_PATH="${OUT_DIR}/aegisvision-${VERSION}-upgrade.tar.gz"
tar -czf "${BUNDLE_PATH}" -C "${WORK_DIR}" manifest.json images.tar.gz web-dist.tar.gz "${EXTRA_TAR_ITEMS[@]}"

echo "=== Done ==="
ls -lh "${BUNDLE_PATH}"
echo "Transfer ${BUNDLE_PATH} to the intranet Linux host and run:"
echo "  ./deploy/scripts/upgrade.sh ${BUNDLE_PATH}"
