#!/usr/bin/env bash
# Compute-node offline upgrade script invoked by host-side aegis-updater (or manually).
# Usage: ./deploy/scripts/upgrade-agent.sh <aegisvision-agent-X.Y.Z-cpu.tar.gz>

set -euo pipefail

BUNDLE="${1:-}"
[[ -n "${BUNDLE}" && -f "${BUNDLE}" ]] || { echo "[ERROR] Bundle file not found: ${BUNDLE}" >&2; exit 1; }

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
AGENT_DIR="${AEGIS_AGENT_COMPOSE_DIR:-$(cd "${SCRIPT_DIR}/../agent" && pwd)}"
AGENT_ENV_FILE="${AGENT_DIR}/.env"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

log() {
  echo "[$(date '+%Y-%m-%d %H:%M:%S')] $*"
}

log "Extracting compute-node bundle ${BUNDLE}..."
tar -xzf "${BUNDLE}" -C "${WORK_DIR}"
[[ -f "${WORK_DIR}/manifest.json" ]] || { echo "[ERROR] Missing manifest.json" >&2; exit 1; }
[[ -f "${WORK_DIR}/agent-images.tar.gz" ]] || { echo "[ERROR] Missing agent-images.tar.gz" >&2; exit 1; }

TARGET_VER="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${WORK_DIR}/manifest.json" | head -n 1)"
VARIANT="$(sed -n 's/.*"variant"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${WORK_DIR}/manifest.json" | head -n 1)"
EXPECTED_SHA="$(sed -n 's/.*"agent-images.tar.gz"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${WORK_DIR}/manifest.json" | head -n 1)"
[[ -n "${TARGET_VER}" ]] || { echo "[ERROR] Could not parse version from manifest.json" >&2; exit 1; }

if [[ -n "${EXPECTED_SHA}" ]]; then
  ACTUAL_SHA="$(sha256sum "${WORK_DIR}/agent-images.tar.gz" | awk '{print $1}')"
  [[ "${ACTUAL_SHA}" == "${EXPECTED_SHA}" ]] || { echo "[ERROR] SHA256 mismatch for agent-images.tar.gz" >&2; exit 1; }
fi

log "Loading compute-node Docker images (v${TARGET_VER}, variant=${VARIANT:-cpu})..."
docker load < "${WORK_DIR}/agent-images.tar.gz"

touch "${AGENT_ENV_FILE}"
if grep -q '^AEGIS_VERSION=' "${AGENT_ENV_FILE}"; then
  sed -i "s|^AEGIS_VERSION=.*|AEGIS_VERSION=${TARGET_VER}|" "${AGENT_ENV_FILE}"
else
  echo "AEGIS_VERSION=${TARGET_VER}" >> "${AGENT_ENV_FILE}"
fi

if [[ "${VARIANT}" == "gpu" ]]; then
  if grep -q '^AEGIS_RUNTIME_TAG=' "${AGENT_ENV_FILE}"; then
    sed -i "s|^AEGIS_RUNTIME_TAG=.*|AEGIS_RUNTIME_TAG=${TARGET_VER}-gpu|" "${AGENT_ENV_FILE}"
  else
    echo "AEGIS_RUNTIME_TAG=${TARGET_VER}-gpu" >> "${AGENT_ENV_FILE}"
  fi
else
  if grep -q '^AEGIS_RUNTIME_TAG=' "${AGENT_ENV_FILE}"; then
    sed -i "s|^AEGIS_RUNTIME_TAG=.*|AEGIS_RUNTIME_TAG=${TARGET_VER}|" "${AGENT_ENV_FILE}"
  fi
fi

log "Recreating aegis-runtime and aegis-agent via docker compose..."
(
  cd "${AGENT_DIR}"
  AEGIS_VERSION="${TARGET_VER}" docker compose -f docker-compose.yml up -d --no-build
)

log "Compute node upgraded to v${TARGET_VER} successfully!"
