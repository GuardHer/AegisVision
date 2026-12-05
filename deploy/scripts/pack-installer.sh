#!/usr/bin/env bash
# Build a self-contained, source-free, air-gapped AegisVision Platform First-Time Installer:
#   aegisvision-<VERSION>-platform-installer-linux-amd64.tar.gz
#
# Usage:
#   ./deploy/scripts/pack-installer.sh \
#     [--version 0.1.0] \
#     [--out-dir ./dist-installer] \
#     [--infra-bundle ./dist-infra/aegisvision-infra-offline.tar.gz] \
#     [--upgrade-bundle ./dist-upgrade/aegisvision-0.1.0-upgrade.tar.gz] \
#     [--bin-dir ./dist-bin]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

VERSION="$(tr -d ' \r\n' < "${REPO_ROOT}/VERSION" 2>/dev/null || echo "0.1.0")"
OUT_DIR="${REPO_ROOT}/dist-installer"
INFRA_BUNDLE=""
UPGRADE_BUNDLE=""
BIN_DIR=""
WEB_DIST_DIR=""
GOPROXY_VAL="${GOPROXY:-https://goproxy.cn,direct}"
NPM_REGISTRY_VAL="${NPM_REGISTRY:-https://registry.npmmirror.com}"
ALPINE_MIRROR_VAL="${ALPINE_MIRROR:-mirrors.aliyun.com}"
DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR-docker.1ms.run}"
if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" && "${DOCKER_REGISTRY_MIRROR_VAL}" != */ ]]; then
  DOCKER_REGISTRY_MIRROR_VAL="${DOCKER_REGISTRY_MIRROR_VAL}/"
fi

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) VERSION="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --infra-bundle) INFRA_BUNDLE="$2"; shift 2 ;;
    --upgrade-bundle) UPGRADE_BUNDLE="$2"; shift 2 ;;
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --web-dist-dir) WEB_DIST_DIR="$2"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 1 ;;
  esac
done

GIT_COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo "dev")"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X aegisvision/backend/internal/version.Version=${VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_COMMIT} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}"

ensure_image() {
  local img="$1"
  if docker image inspect "${img}" >/dev/null 2>&1; then return 0; fi
  if [[ -n "${DOCKER_REGISTRY_MIRROR_VAL}" ]]; then
    if docker pull "${DOCKER_REGISTRY_MIRROR_VAL}${img}"; then
      docker tag "${DOCKER_REGISTRY_MIRROR_VAL}${img}" "${img}"
      return 0
    fi
  fi
  docker pull "${img}"
}

build_host_binaries() {
  local dst_bin_dir="$1"
  mkdir -p "${dst_bin_dir}"
  if [[ -n "${BIN_DIR}" && -f "${BIN_DIR}/aegisctl" && -f "${BIN_DIR}/aegis-updater" ]]; then
    echo "  -> Reusing prebuilt host binaries from ${BIN_DIR}"
    cp -f "${BIN_DIR}/aegisctl" "${dst_bin_dir}/aegisctl"
    cp -f "${BIN_DIR}/aegis-updater" "${dst_bin_dir}/aegis-updater"
    chmod 0755 "${dst_bin_dir}/aegisctl" "${dst_bin_dir}/aegis-updater"
    return 0
  fi

  if command -v go >/dev/null 2>&1; then
    echo "  -> Compiling static Linux amd64 aegisctl & aegis-updater via local go"
    (
      cd "${REPO_ROOT}/backend"
      CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOPROXY="${GOPROXY_VAL}" go build -trimpath -ldflags="${LDFLAGS}" -o "${dst_bin_dir}/aegisctl" ./cmd/aegisctl
      CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOPROXY="${GOPROXY_VAL}" go build -trimpath -ldflags="${LDFLAGS}" -o "${dst_bin_dir}/aegis-updater" ./cmd/aegis-updater
    )
  else
    echo "  -> Compiling static Linux amd64 aegisctl & aegis-updater via golang:1.26-alpine"
    ensure_image "golang:1.26-alpine"
    local vol_flags=()
    if [[ -n "${JENKINS_HOME:-}" && -f /.dockerenv ]]; then
      vol_flags=(--volumes-from "$(hostname)")
    else
      vol_flags=(-v "${REPO_ROOT}/backend:/src/backend" -v "${dst_bin_dir}:/out")
    fi
    if [[ -n "${JENKINS_HOME:-}" && -f /.dockerenv ]]; then
      docker run --rm --pull=never "${vol_flags[@]}" \
        -u "$(id -u):$(id -g)" \
        -w "${REPO_ROOT}/backend" \
        -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 -e "GOPROXY=${GOPROXY_VAL}" \
        -e "GOCACHE=/tmp/gocache" -e "GOMODCACHE=/tmp/gomod" \
        golang:1.26-alpine sh -c "
          set -euo pipefail
          go build -trimpath -ldflags='${LDFLAGS}' -o '${dst_bin_dir}/aegisctl' ./cmd/aegisctl
          go build -trimpath -ldflags='${LDFLAGS}' -o '${dst_bin_dir}/aegis-updater' ./cmd/aegis-updater
        "
    else
      docker run --rm "${vol_flags[@]}" \
        -w /src/backend \
        -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 -e "GOPROXY=${GOPROXY_VAL}" \
        golang:1.26-alpine sh -c "
          set -euo pipefail
          go build -trimpath -ldflags='${LDFLAGS}' -o /out/aegisctl ./cmd/aegisctl
          go build -trimpath -ldflags='${LDFLAGS}' -o /out/aegis-updater ./cmd/aegis-updater
        "
    fi
  fi
  chmod 0755 "${dst_bin_dir}/aegisctl" "${dst_bin_dir}/aegis-updater"
}

mkdir -p "${OUT_DIR}"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

PKG_NAME="aegisvision-${VERSION}-platform-installer"
STAGE="${WORK_DIR}/${PKG_NAME}"
mkdir -p "${STAGE}/bin" "${STAGE}/bundles" "${STAGE}/deploy/swarm" "${STAGE}/deploy/nginx" "${STAGE}/deploy/mediamtx" "${STAGE}/deploy/vector" "${STAGE}/deploy/ha/keepalived" "${STAGE}/deploy/scripts"

echo "=== [1/5] Building static Linux host binaries (aegisctl, aegis-updater) ==="
build_host_binaries "${STAGE}/bin"

echo "=== [2/5] Preparing infrastructure offline images ==="
if [[ -z "${INFRA_BUNDLE}" || ! -f "${INFRA_BUNDLE}" ]]; then
  INFRA_TMP_DIR="${WORK_DIR}/infra-build"
  DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR_VAL%/}" \
    "${SCRIPT_DIR}/pack-infra-offline.sh" --out-dir "${INFRA_TMP_DIR}"
  INFRA_BUNDLE="${INFRA_TMP_DIR}/aegisvision-infra-offline.tar.gz"
else
  echo "  -> Reusing existing infra bundle: ${INFRA_BUNDLE}"
fi
tar -xzf "${INFRA_BUNDLE}" -C "${STAGE}/bundles" infra-images.tar.gz

echo "=== [3/5] Preparing application upgrade bundle (v${VERSION}) ==="
if [[ -z "${UPGRADE_BUNDLE}" || ! -f "${UPGRADE_BUNDLE}" ]]; then
  UPG_TMP_DIR="${WORK_DIR}/upg-build"
  UPG_EXTRA_ARGS=(--bin-dir "${BIN_DIR:-${STAGE}/bin}")
  if [[ -n "${WEB_DIST_DIR}" ]]; then
    UPG_EXTRA_ARGS+=(--web-dist-dir "${WEB_DIST_DIR}")
  fi
  GOPROXY="${GOPROXY_VAL}" \
  NPM_REGISTRY="${NPM_REGISTRY_VAL}" \
  ALPINE_MIRROR="${ALPINE_MIRROR_VAL}" \
  DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR_VAL%/}" \
    "${SCRIPT_DIR}/pack-upgrade.sh" --version "${VERSION}" --out-dir "${UPG_TMP_DIR}" "${UPG_EXTRA_ARGS[@]}"
  UPGRADE_BUNDLE="${UPG_TMP_DIR}/aegisvision-${VERSION}-upgrade.tar.gz"
else
  echo "  -> Reusing existing upgrade bundle: ${UPGRADE_BUNDLE}"
fi
cp -f "${UPGRADE_BUNDLE}" "${STAGE}/bundles/aegisvision-${VERSION}-upgrade.tar.gz"

echo "=== [4/5] Staging runtime deploy manifests, scripts, and install.sh ==="
cp -f "${REPO_ROOT}/deploy/cluster.yaml.example" "${STAGE}/deploy/"
cp -f "${REPO_ROOT}/deploy/swarm/stack.infra.yml" "${STAGE}/deploy/swarm/"
cp -f "${REPO_ROOT}/deploy/swarm/stack.app.yml" "${STAGE}/deploy/swarm/"
cp -f "${REPO_ROOT}/deploy/swarm/stack.ha.yml" "${STAGE}/deploy/swarm/"
cp -f "${REPO_ROOT}/deploy/swarm/.env.example" "${STAGE}/deploy/swarm/"
cp -f "${REPO_ROOT}/deploy/nginx/nginx.conf" "${STAGE}/deploy/nginx/"
cp -f "${REPO_ROOT}/deploy/mediamtx/mediamtx.yml" "${STAGE}/deploy/mediamtx/"
if [[ -f "${REPO_ROOT}/deploy/vector/vector-platform.yaml" ]]; then
  cp -f "${REPO_ROOT}/deploy/vector/vector-platform.yaml" "${STAGE}/deploy/vector/"
fi
cp -f "${REPO_ROOT}/deploy/ha/keepalived/"* "${STAGE}/deploy/ha/keepalived/"
cp -f "${REPO_ROOT}/deploy/scripts/upgrade.sh" "${STAGE}/deploy/scripts/"
cp -f "${REPO_ROOT}/deploy/scripts/install-updater.sh" "${STAGE}/deploy/scripts/"
if [[ -f "${REPO_ROOT}/deploy/scripts/upgrade-agent.sh" ]]; then
  cp -f "${REPO_ROOT}/deploy/scripts/upgrade-agent.sh" "${STAGE}/deploy/scripts/"
fi
chmod +x "${STAGE}/deploy/scripts/"*.sh "${STAGE}/deploy/ha/keepalived/check_aegis_edge.sh"

cat > "${STAGE}/install.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ "${1:-}" == "join" || "${1:-}" == "deploy" || "${1:-}" == "status" || "${1:-}" == "upgrade" || "${1:-}" == "rollback" || "${1:-}" == "uninstall" ]]; then
  SUBCMD="$1"; shift
  exec "${SCRIPT_DIR}/bin/aegisctl" "${SUBCMD}" --bundle-dir "${SCRIPT_DIR}" "$@"
fi
exec "${SCRIPT_DIR}/bin/aegisctl" init --bundle-dir "${SCRIPT_DIR}" "$@"
EOF
chmod +x "${STAGE}/install.sh"

cat > "${STAGE}/uninstall.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "${SCRIPT_DIR}/bin/aegisctl" uninstall "$@"
EOF
chmod +x "${STAGE}/uninstall.sh"

cat > "${STAGE}/README-INSTALL.md" <<EOF
# AegisVision v${VERSION} Air-Gapped Platform Installer

Prerequisites: Linux (amd64) with Docker Engine pre-installed. No internet, Git, Go, or Node required.

## 1. Single-Node First-Time Install
\`\`\`bash
tar -xzf aegisvision-${VERSION}-platform-installer-linux-amd64.tar.gz
cd ${PKG_NAME}
sudo ./install.sh --mode single --advertise-ip <SERVER_IP> --http-port 8088 --non-interactive
\`\`\`

## 2. Two-Node HA + Split Base Infra (e.g. DB on VM1, MinIO/MediaMTX on VM2)
1. On **VM1 (Primary Manager)**:
\`\`\`bash
sudo ./install.sh --mode ha-primary --advertise-ip 192.168.0.114 --defer-stacks --non-interactive
\`\`\`
2. On **VM2 (Worker)** (copy the same tarball and run the \`join\` command printed by VM1):
\`\`\`bash
sudo ./bin/aegisctl join --manager-ip 192.168.0.114 --join-token <TOKEN> --updater-token <UPDATER_TOKEN>
\`\`\`
3. On **VM1**, edit \`/opt/aegis/deploy/cluster.yaml\` (assign \`infra.placement\` & \`peer_updaters\`) and deploy:
\`\`\`bash
sudo ./bin/aegisctl deploy --config /opt/aegis/deploy/cluster.yaml
\`\`\`
EOF

echo "=== [5/5] Generating manifest.json & final platform installer tarball ==="
INFRA_SHA="$(sha256sum "${STAGE}/bundles/infra-images.tar.gz" | awk '{print $1}')"
UPG_SHA="$(sha256sum "${STAGE}/bundles/aegisvision-${VERSION}-upgrade.tar.gz" | awk '{print $1}')"
CTL_SHA="$(sha256sum "${STAGE}/bin/aegisctl" | awk '{print $1}')"
UPD_SHA="$(sha256sum "${STAGE}/bin/aegis-updater" | awk '{print $1}')"

cat > "${STAGE}/manifest.json" <<EOF
{
  "bundle_type": "platform-installer",
  "version": "${VERSION}",
  "git_commit": "${GIT_COMMIT}",
  "build_time": "${BUILD_TIME}",
  "sha256": {
    "bin/aegisctl": "${CTL_SHA}",
    "bin/aegis-updater": "${UPD_SHA}",
    "bundles/infra-images.tar.gz": "${INFRA_SHA}",
    "bundles/aegisvision-${VERSION}-upgrade.tar.gz": "${UPG_SHA}"
  }
}
EOF

OUT_ARCHIVE="${OUT_DIR}/aegisvision-${VERSION}-platform-installer-linux-amd64.tar.gz"
tar -czf "${OUT_ARCHIVE}" -C "${WORK_DIR}" "${PKG_NAME}"

echo "=== Done ==="
ls -lh "${OUT_ARCHIVE}"
