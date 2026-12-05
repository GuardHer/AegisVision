#!/usr/bin/env bash
# Export persistent AegisVision infrastructure images into a single air-gapped bootstrap archive:
#   aegisvision-infra-offline.tar.gz
#
# Run ONCE when setting up a brand-new air-gapped Linux server.
# Subsequent application upgrades only need the small bundle from pack-upgrade.sh.
#
# Usage:
#   ./deploy/scripts/pack-infra-offline.sh [--out-dir ./dist-upgrade]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
OUT_DIR="${REPO_ROOT}/dist-upgrade"
DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR-docker.1ms.run}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --out-dir)
      OUT_DIR="$2"
      shift 2
      ;;
    --registry-mirror)
      DOCKER_REGISTRY_MIRROR_VAL="$2"
      shift 2
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" && "${DOCKER_REGISTRY_MIRROR_VAL}" != */ ]]; then
  DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR_VAL}/"
fi

INFRA_IMAGES=(
  "nginx:1.30-alpine"
  "postgres:16-alpine"
  "redis:7-alpine"
  "rabbitmq:4.4-management-alpine"
  "minio/minio:RELEASE.2025-04-22T22-12-26Z"
  "minio/mc:RELEASE.2025-04-16T18-13-26Z"
  "bluenviron/mediamtx:1.22.1"
  "victoriametrics/victoria-logs:v1.55.0"
  "timberio/vector:0.63.0-debian"
  "registry:3"
)

mkdir -p "${OUT_DIR}"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

echo "=== [1/3] Ensuring all ${#INFRA_IMAGES[@]} infrastructure images exist locally ==="
for img in "${INFRA_IMAGES[@]}"; do
  if docker image inspect "${img}" >/dev/null 2>&1; then
    echo "  -> Cached locally: ${img}"
    continue
  fi
  if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" ]]; then
    echo "  -> Pulling ${DOCKER_REGISTRY_MIRROR_VAL}${img} and tagging as ${img}"
    if docker pull "${DOCKER_REGISTRY_MIRROR_VAL}${img}"; then
      docker tag "${DOCKER_REGISTRY_MIRROR_VAL}${img}" "${img}"
      continue
    fi
    echo "  -> Mirror pull failed for ${img}, falling back to default registry"
  fi
  echo "  -> Pulling ${img}"
  docker pull "${img}"
done

echo "=== [2/3] Exporting infra-images.tar.gz ==="
if command -v pigz >/dev/null 2>&1; then
  docker save "${INFRA_IMAGES[@]}" | pigz -c > "${WORK_DIR}/infra-images.tar.gz"
else
  docker save "${INFRA_IMAGES[@]}" | gzip -c > "${WORK_DIR}/infra-images.tar.gz"
fi

echo "=== [3/3] Generating manifest & final archive ==="
INFRA_SHA="$(sha256sum "${WORK_DIR}/infra-images.tar.gz" | awk '{print $1}')"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

cat > "${WORK_DIR}/manifest.json" <<EOF
{
  "bundle_type": "infra-offline",
  "build_time": "${BUILD_TIME}",
  "images": [
    "nginx:1.30-alpine",
    "postgres:16-alpine",
    "redis:7-alpine",
    "rabbitmq:4.4-management-alpine",
    "minio/minio:RELEASE.2025-04-22T22-12-26Z",
    "minio/mc:RELEASE.2025-04-16T18-13-26Z",
    "bluenviron/mediamtx:1.22.1",
    "victoriametrics/victoria-logs:v1.55.0",
    "timberio/vector:0.63.0-debian",
    "registry:3"
  ],
  "sha256": {
    "infra-images.tar.gz": "${INFRA_SHA}"
  }
}
EOF

BUNDLE_PATH="${OUT_DIR}/aegisvision-infra-offline.tar.gz"
tar -czf "${BUNDLE_PATH}" -C "${WORK_DIR}" manifest.json infra-images.tar.gz

echo "=== Done ==="
ls -lh "${BUNDLE_PATH}"
echo "On a brand-new air-gapped Linux server, run:"
echo "  ./deploy/scripts/upgrade.sh --init-infra ${BUNDLE_PATH}"
