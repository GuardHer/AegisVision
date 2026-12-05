#!/usr/bin/env bash
# Install or update the host-side aegis-updater systemd daemon for Web UI zero-downtime upgrades.
# Usage: sudo ./deploy/scripts/install-updater.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
SWARM_DIR="${REPO_ROOT}/deploy/swarm"
ENV_FILE="${AEGIS_ENV_FILE:-${SWARM_DIR}/.env}"

if [[ "${EUID}" -ne 0 ]]; then
  echo "[ERROR] Please run as root (sudo $0)" >&2
  exit 1
fi

mkdir -p /opt/aegis/bundles /opt/aegis/state /opt/aegis/web /opt/aegis/backups /opt/aegis/agent-upgrades
chmod 1777 /opt/aegis/agent-upgrades

APP_VERSION="$(tr -d ' \r\n' < "${REPO_ROOT}/VERSION" 2>/dev/null || echo 0.1.0)"
GIT_COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X aegisvision/backend/internal/version.Version=${APP_VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_COMMIT} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}"

echo "[1/4] Installing static Linux binary /usr/local/bin/aegis-updater (v${APP_VERSION})..."
PREBUILT_BIN="${AEGIS_UPDATER_BIN:-${REPO_ROOT}/bin/aegis-updater}"
if [[ -f "${PREBUILT_BIN}" ]]; then
  echo "  -> Using prebuilt binary: ${PREBUILT_BIN}"
  cp -f "${PREBUILT_BIN}" /usr/local/bin/aegis-updater.new
elif command -v go >/dev/null 2>&1; then
  (
    cd "${REPO_ROOT}/backend"
    CGO_ENABLED=0 GOOS=linux GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" go build -trimpath -ldflags="${LDFLAGS}" -o /usr/local/bin/aegis-updater.new ./cmd/aegis-updater
  )
else
  docker run --rm \
    -v "${REPO_ROOT}/backend:/src" \
    -v /usr/local/bin:/out \
    -w /src \
    -e CGO_ENABLED=0 \
    -e GOOS=linux \
    -e GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" \
    golang:1.26-alpine \
    go build -trimpath -ldflags="${LDFLAGS}" -o /out/aegis-updater.new ./cmd/aegis-updater
fi
chmod 0755 /usr/local/bin/aegis-updater.new
mv -f /usr/local/bin/aegis-updater.new /usr/local/bin/aegis-updater

echo "[2/4] Ensuring updater credentials in ${ENV_FILE}..."
touch "${ENV_FILE}"
# shellcheck disable=SC1090
set -a && source "${ENV_FILE}" && set +a

UPDATER_PORT="${AEGIS_UPDATER_PORT:-18090}"
HOST_IP="${AEGIS_SWARM_ADVERTISE_ADDR:-$(hostname -I | awk '{print $1}')}"
UPDATER_TOKEN="${AEGIS_UPDATER_TOKEN:-}"
if [[ -z "${UPDATER_TOKEN}" ]]; then
  UPDATER_TOKEN="$(openssl rand -hex 24 2>/dev/null || head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
fi
UPDATER_URL="${AEGIS_UPDATER_URL:-http://${HOST_IP}:${UPDATER_PORT}}"

upsert_env() {
  local key="$1" val="$2"
  if grep -q "^${key}=" "${ENV_FILE}"; then
    sed -i "s|^${key}=.*|${key}=${val}|" "${ENV_FILE}"
  else
    echo "${key}=${val}" >> "${ENV_FILE}"
  fi
}

upsert_env "AEGIS_UPDATER_URL" "${UPDATER_URL}"
upsert_env "AEGIS_UPDATER_TOKEN" "${UPDATER_TOKEN}"

echo "[3/4] Writing /etc/systemd/system/aegis-updater.service..."
cat > /etc/systemd/system/aegis-updater.service <<EOF
[Unit]
Description=AegisVision Host Zero-Downtime Updater Daemon
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/aegis-updater
Environment=AEGIS_UPDATER_ADDR=0.0.0.0:${UPDATER_PORT}
Environment=AEGIS_UPDATER_TOKEN=${UPDATER_TOKEN}
Environment=AEGIS_BUNDLES_DIR=/opt/aegis/bundles
Environment=AEGIS_STATE_DIR=${AEGIS_STATE_DIR:-/opt/aegis/state}
Environment=AEGIS_WEB_ROOT=${AEGIS_WEB_ROOT:-/opt/aegis/web}
Environment=AEGIS_UPGRADE_SCRIPT=${SCRIPT_DIR}/upgrade.sh
Environment=AEGIS_AGENT_UPGRADES_DIR=/opt/aegis/agent-upgrades
Environment=AEGIS_AGENT_UPGRADE_SCRIPT=${SCRIPT_DIR}/upgrade-agent.sh
Environment=AEGIS_ENV_FILE=${ENV_FILE}
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF

echo "[4/4] Enabling and starting aegis-updater..."
systemctl daemon-reload
systemctl enable aegis-updater >/dev/null
systemctl restart aegis-updater

sleep 1
curl -fsS "http://127.0.0.1:${UPDATER_PORT}/healthz" && echo ""
echo "aegis-updater is ready at ${UPDATER_URL}."
echo "Re-deploy aegis-app stack (or run upgrade.sh) so aegis-api picks up AEGIS_UPDATER_URL and AEGIS_UPDATER_TOKEN."
