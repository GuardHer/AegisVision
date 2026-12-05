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
BIN_DIR=""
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

AGENT_TAG="aegisvision/aegis-agent:${VERSION}"
VECTOR_AGENT_IMAGE="timberio/vector:0.63.0-alpine"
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
ensure_image "alpine:3.23"
if [[ -n "${BIN_DIR}" && -x "${BIN_DIR}/aegis-agent" ]]; then
  echo "  -> Packaging pre-built binary for ${AGENT_TAG} (fast path)"
  AGENT_CTX="${WORK_DIR}/ctx-agent"
  mkdir -p "${AGENT_CTX}"
  cp -f "${BIN_DIR}/aegis-agent" "${AGENT_CTX}/aegis-agent"
  chmod 0755 "${AGENT_CTX}/aegis-agent"
  cat > "${AGENT_CTX}/Dockerfile" <<'EOF'
ARG DOCKER_REGISTRY_MIRROR=
FROM ${DOCKER_REGISTRY_MIRROR}alpine:3.23 AS runtime
ARG ALPINE_MIRROR=mirrors.aliyun.com
RUN if [ -n "${ALPINE_MIRROR}" ]; then sed -i "s|dl-cdn.alpinelinux.org|${ALPINE_MIRROR}|g" /etc/apk/repositories; fi && \
    apk add --no-cache ca-certificates tzdata && \
    adduser -D -u 10001 aegis && \
    mkdir -p /data /var/lib/aegis/operators && \
    chown -R aegis:aegis /data /var/lib/aegis
ARG AEGIS_VERSION=0.1.0
LABEL org.opencontainers.image.title="AegisVision Compute Agent" \
      org.opencontainers.image.version="${AEGIS_VERSION}"
WORKDIR /app
COPY aegis-agent /app/aegis-agent
USER aegis
VOLUME ["/data", "/var/lib/aegis/operators"]
ENTRYPOINT ["/app/aegis-agent"]
CMD ["-config", "/etc/aegis/agent.yaml"]
EOF
  docker build \
    --build-arg "ALPINE_MIRROR=${ALPINE_MIRROR_VAL}" \
    --build-arg "AEGIS_VERSION=${VERSION}" \
    -t "${AGENT_TAG}" \
    "${AGENT_CTX}"
  rm -rf "${AGENT_CTX}"
else
  ensure_image "golang:1.26-alpine"
  docker build \
    -f "${REPO_ROOT}/deploy/agent/Dockerfile.agent" \
    --build-arg "AEGIS_VERSION=${VERSION}" \
    --build-arg "GIT_COMMIT=${GIT_COMMIT}" \
    --build-arg "BUILD_TIME=${BUILD_TIME}" \
    --build-arg "GOPROXY=${GOPROXY_VAL}" \
    --build-arg "ALPINE_MIRROR=${ALPINE_MIRROR_VAL}" \
    -t "${AGENT_TAG}" \
    "${REPO_ROOT}"
fi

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

echo "=== [3/3] Exporting agent-images.tar.gz, installer scripts & manifest ==="
ensure_image "${VECTOR_AGENT_IMAGE}"
if command -v pigz >/dev/null 2>&1; then
  docker save "${AGENT_TAG}" "${RUNTIME_TAG}" "${VECTOR_AGENT_IMAGE}" | pigz -c > "${WORK_DIR}/agent-images.tar.gz"
else
  docker save "${AGENT_TAG}" "${RUNTIME_TAG}" "${VECTOR_AGENT_IMAGE}" | gzip -c > "${WORK_DIR}/agent-images.tar.gz"
fi
IMG_SHA="$(sha256sum "${WORK_DIR}/agent-images.tar.gz" | awk '{print $1}')"

# Embed first-time compute-node installer assets alongside root manifest.json & agent-images.tar.gz
# (100% backward-compatible with upgrade-agent.sh & Web UI batch compute-node upgrades)
mkdir -p "${WORK_DIR}/bin" "${WORK_DIR}/deploy/agent" "${WORK_DIR}/deploy/scripts" "${WORK_DIR}/deploy/vector"
cp -f "${REPO_ROOT}/deploy/agent/docker-compose.yml" "${WORK_DIR}/deploy/agent/"
cp -f "${REPO_ROOT}/deploy/agent/agent.yaml.example" "${WORK_DIR}/deploy/agent/"
if [[ -f "${REPO_ROOT}/deploy/vector/vector-agent.yaml" ]]; then
  cp -f "${REPO_ROOT}/deploy/vector/vector-agent.yaml" "${WORK_DIR}/deploy/vector/"
fi
if [[ -f "${REPO_ROOT}/deploy/scripts/upgrade-agent.sh" ]]; then
  cp -f "${REPO_ROOT}/deploy/scripts/upgrade-agent.sh" "${WORK_DIR}/deploy/scripts/"
  chmod +x "${WORK_DIR}/deploy/scripts/upgrade-agent.sh"
fi

LDFLAGS="-s -w -X aegisvision/backend/internal/version.Version=${VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_COMMIT} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}"
if [[ -n "${BIN_DIR}" && -f "${BIN_DIR}/aegisctl" && -f "${BIN_DIR}/aegis-updater" ]]; then
  cp -f "${BIN_DIR}/aegisctl" "${WORK_DIR}/bin/aegisctl"
  cp -f "${BIN_DIR}/aegis-updater" "${WORK_DIR}/bin/aegis-updater"
elif command -v go >/dev/null 2>&1; then
  (
    cd "${REPO_ROOT}/backend"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOPROXY="${GOPROXY_VAL}" go build -trimpath -ldflags="${LDFLAGS}" -o "${WORK_DIR}/bin/aegisctl" ./cmd/aegisctl
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOPROXY="${GOPROXY_VAL}" go build -trimpath -ldflags="${LDFLAGS}" -o "${WORK_DIR}/bin/aegis-updater" ./cmd/aegis-updater
  )
fi
chmod +x "${WORK_DIR}/bin/"* 2>/dev/null || true

cat > "${WORK_DIR}/install-agent.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "${SCRIPT_DIR}/bin/aegisctl" agent-install --bundle-dir "${SCRIPT_DIR}" "$@"
EOF
chmod +x "${WORK_DIR}/install-agent.sh"

cat > "${WORK_DIR}/manifest.json" <<EOF
{
  "bundle_type": "compute-node",
  "version": "${VERSION}",
  "variant": "${VARIANT}",
  "git_commit": "${GIT_COMMIT}",
  "build_time": "${BUILD_TIME}",
  "images": [
    "${AGENT_TAG}",
    "${RUNTIME_TAG}",
    "${VECTOR_AGENT_IMAGE}"
  ],
  "sha256": {
    "agent-images.tar.gz": "${IMG_SHA}"
  }
}
EOF

BUNDLE_PATH="${OUT_DIR}/aegisvision-agent-${VERSION}-${VARIANT}.tar.gz"
tar -czf "${BUNDLE_PATH}" -C "${WORK_DIR}" manifest.json agent-images.tar.gz install-agent.sh bin deploy

echo "=== Done ==="
ls -lh "${BUNDLE_PATH}"
echo "First-time compute-node install:"
echo "  tar -xzf ${BUNDLE_PATH} && sudo ./install-agent.sh --platform-ip <PLATFORM_IP> --agent-token <TOKEN>"
echo "Or upload ${BUNDLE_PATH} directly in Web UI -> System Upgrade -> Compute Nodes Batch Upgrade."
