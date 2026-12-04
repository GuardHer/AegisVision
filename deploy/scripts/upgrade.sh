#!/usr/bin/env bash
# Zero-downtime air-gapped upgrade & rollback script for AegisVision on Linux (Docker Swarm).
#
# Guarantees during upgrade:
#   - Infrastructure stack (Postgres, Redis, RabbitMQ, MinIO, MediaMTX, Nginx) is NEVER restarted.
#   - Go services roll over with Swarm `order: start-first` + `/readyz` healthchecks + auto-rollback.
#   - Frontend dist/ swaps via atomic symlink (`ln -sfn`) while preserving previous `static/` chunks
#     so open browser tabs never hit chunk 404 or drop active WebRTC streams.
#
# Usage:
#   ./deploy/scripts/upgrade.sh --init-infra                 # First-time bootstrap of Swarm + infra stack
#   ./deploy/scripts/upgrade.sh <aegisvision-X.Y.Z-upgrade.tar.gz>  # Zero-downtime upgrade
#   ./deploy/scripts/upgrade.sh --rollback                   # Zero-downtime rollback to previous version

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SWARM_DIR="$(cd "${SCRIPT_DIR}/../swarm" && pwd)"
ENV_FILE="${AEGIS_ENV_FILE:-${SWARM_DIR}/.env}"

if [[ -f "${ENV_FILE}" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
fi

AEGIS_WEB_ROOT="${AEGIS_WEB_ROOT:-/opt/aegis/web}"
AEGIS_STATE_DIR="${AEGIS_STATE_DIR:-/opt/aegis/state}"
AEGIS_BACKUP_DIR="${AEGIS_BACKUP_DIR:-/opt/aegis/backups}"
AEGIS_HA_ENABLED="${AEGIS_HA_ENABLED:-false}"
AEGIS_REGISTRY="${AEGIS_REGISTRY:-}"
if [[ -n "${AEGIS_REGISTRY}" && "${AEGIS_REGISTRY}" != */ ]]; then
  AEGIS_REGISTRY="${AEGIS_REGISTRY}/"
fi
export AEGIS_REGISTRY
AEGIS_WEB_SYNC_HOSTS="${AEGIS_WEB_SYNC_HOSTS:-}"
AEGIS_WEB_SYNC_USER="${AEGIS_WEB_SYNC_USER:-root}"
STATE_FILE="${AEGIS_STATE_DIR}/version.state"
APP_STACK="aegis-app"
INFRA_STACK="aegis-infra"
SWARM_NET="aegis-swarm-net"
APP_SERVICES=(aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher)
CLEANUP_DIR=""

cleanup_tmp() {
  if [[ -n "${CLEANUP_DIR}" && -d "${CLEANUP_DIR}" ]]; then
    rm -rf "${CLEANUP_DIR}"
  fi
}
trap cleanup_tmp EXIT

log() {
  echo "[$(date '+%Y-%m-%d %H:%M:%S')] $*"
}

die() {
  echo "[ERROR] $*" >&2
  exit 1
}

ensure_swarm_and_network() {
  if [[ "$(docker info --format '{{.Swarm.LocalNodeState}}' 2>/dev/null || echo inactive)" != "active" ]]; then
    local adv_ip="${AEGIS_SWARM_ADVERTISE_ADDR:-}"
    if [[ -z "${adv_ip}" ]]; then
      adv_ip="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
    fi
    if [[ -n "${adv_ip}" ]]; then
      log "Initializing single-node Docker Swarm (advertise-addr=${adv_ip})..."
      docker swarm init --advertise-addr "${adv_ip}" >/dev/null
    else
      log "Initializing single-node Docker Swarm..."
      docker swarm init >/dev/null
    fi
  fi
  if [[ "$(docker network inspect --format '{{.Scope}}' "${SWARM_NET}" 2>/dev/null || echo none)" != "swarm" ]]; then
    log "Creating attachable overlay network '${SWARM_NET}'..."
    docker network create --driver overlay --attachable "${SWARM_NET}" >/dev/null
  fi
}

replicas_converged() {
  local spec="$1"
  [[ "${spec}" == */* ]] || return 1
  local running="${spec%%/*}"
  local desired="${spec##*/}"
  [[ "${running}" =~ ^[0-9]+$ && "${desired}" =~ ^[0-9]+$ ]] || return 1
  (( desired > 0 && running == desired ))
}

wait_stack_converged() {
  local target_ver="$1"
  local timeout_s="${2:-180}"
  local start_ts
  start_ts="$(date +%s)"

  log "Waiting for Swarm services in stack '${APP_STACK}' to converge to v${target_ver}..."
  while true; do
    local all_ok=1
    for svc in "${APP_SERVICES[@]}"; do
      local full_svc="${APP_STACK}_${svc}"
      local state
      state="$(docker service inspect --format '{{.UpdateStatus.State}}' "${full_svc}" 2>/dev/null || echo "")"
      local replicas
      replicas="$(docker service ls --format '{{.Name}} {{.Replicas}}' 2>/dev/null | awk -v s="${full_svc}" '$1==s {print $2}')"
      if [[ "${state}" == "rollback_completed" || "${state}" == "rollback_started" || "${state}" == "paused" ]]; then
        die "Service ${full_svc} entered failure/rollback state (${state}). Inspect with: docker service ps ${full_svc}"
      fi
      if [[ "${state}" == "updating" ]] || ! replicas_converged "${replicas}"; then
        all_ok=0
      fi
    done

    if [[ "${all_ok}" -eq 1 ]]; then
      log "All 5 Go services converged cleanly to v${target_ver}!"
      return 0
    fi

    if (( $(date +%s) - start_ts > timeout_s )); then
      die "Timed out waiting for stack '${APP_STACK}' to converge after ${timeout_s}s."
    fi
    sleep 3
  done
}

push_images_to_registry() {
  local target_ver="$1"
  [[ -n "${AEGIS_REGISTRY}" ]] || return 0
  log "Pushing 5 Go service images to internal registry '${AEGIS_REGISTRY}'..."
  for svc in "${APP_SERVICES[@]}"; do
    local src="aegisvision/${svc}:${target_ver}"
    local dst="${AEGIS_REGISTRY}aegisvision/${svc}:${target_ver}"
    docker tag "${src}" "${dst}"
    docker push "${dst}" >/dev/null
    log "  -> Pushed ${dst}"
  done
}

deploy_app_stack() {
  local target_ver="$1"
  local compose_args=(-c "${SWARM_DIR}/stack.app.yml")
  if [[ "${AEGIS_HA_ENABLED}" == "true" ]]; then
    compose_args+=(-c "${SWARM_DIR}/stack.ha.yml")
  fi
  local resolve_args=()
  if [[ -z "${AEGIS_REGISTRY}" ]]; then
    resolve_args=(--resolve-image never)
  fi
  AEGIS_VERSION="${target_ver}" docker stack deploy "${resolve_args[@]}" "${compose_args[@]}" "${APP_STACK}"
}

backup_postgres() {
  local tag="$1"
  mkdir -p "${AEGIS_BACKUP_DIR}"
  local pg_cid
  pg_cid="$(docker ps -q --filter "name=${INFRA_STACK}_postgres" | head -n 1 || true)"
  if [[ -z "${pg_cid}" ]]; then
    log "Local Postgres container not found in stack '${INFRA_STACK}' (external or remote PG host='${POSTGRES_HOST:-postgres}'); skipping local pre-upgrade dump."
    return 0
  fi
  local dump_file="${AEGIS_BACKUP_DIR}/pg-${tag}-$(date +%Y%m%d-%H%M%S).sql.gz"
  log "Backing up PostgreSQL to ${dump_file}..."
  docker exec "${pg_cid}" pg_dump -U "${POSTGRES_USER:-aegis}" "${POSTGRES_DB:-aegisvision}" | gzip -c > "${dump_file}"
}

run_db_migrate() {
  local target_ver="$1"
  local pg_host="${POSTGRES_HOST:-postgres}"
  local pg_port="${POSTGRES_PORT:-5432}"
  local dsn="postgres://${POSTGRES_USER:-aegis}:${POSTGRES_PASSWORD:-aegis_dev_change_me}@${pg_host}:${pg_port}/${POSTGRES_DB:-aegisvision}?sslmode=disable"
  log "Running one-shot database migration using aegis-api:${target_ver} (pg=${pg_host}:${pg_port})..."
  docker run --rm \
    --network "${SWARM_NET}" \
    -e "AEGIS_POSTGRES_DSN=${dsn}" \
    "aegisvision/aegis-api:${target_ver}" \
    migrate up
}

sync_web_to_peers() {
  local target_ver="$1"
  local web_tar="$2"
  [[ -n "${AEGIS_WEB_SYNC_HOSTS}" ]] || return 0
  for host in ${AEGIS_WEB_SYNC_HOSTS}; do
    log "Syncing frontend v${target_ver} to peer edge host ${AEGIS_WEB_SYNC_USER}@${host}..."
    ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "${AEGIS_WEB_SYNC_USER}@${host}" \
      "set -euo pipefail
      RELEASE_DIR='${AEGIS_WEB_ROOT}/releases/${target_ver}'
      TMP_DIR='${AEGIS_WEB_ROOT}/releases/.staging-${target_ver}-\$\$'
      mkdir -p '${AEGIS_WEB_ROOT}/releases'
      rm -rf \"\${TMP_DIR}\"
      mkdir -p \"\${TMP_DIR}\"
      tar -xzf - -C \"\${TMP_DIR}\"
      if [[ -L '${AEGIS_WEB_ROOT}/current' ]]; then
        PREV_DIR=\"\$(readlink -f '${AEGIS_WEB_ROOT}/current' || true)\"
        if [[ -n \"\${PREV_DIR}\" && -d \"\${PREV_DIR}/static\" ]]; then
          mkdir -p \"\${TMP_DIR}/static\"
          cp -rn \"\${PREV_DIR}/static/.\" \"\${TMP_DIR}/static/\" 2>/dev/null || true
        fi
      fi
      rm -rf \"\${RELEASE_DIR}\"
      mv \"\${TMP_DIR}\" \"\${RELEASE_DIR}\"
      ln -sfn 'releases/${target_ver}' '${AEGIS_WEB_ROOT}/current.next'
      mv -Tf '${AEGIS_WEB_ROOT}/current.next' '${AEGIS_WEB_ROOT}/current'" < "${web_tar}"
    log "  -> Synced frontend v${target_ver} on ${host}."
  done
}

rollback_web_on_peers() {
  local target_ver="$1"
  [[ -n "${AEGIS_WEB_SYNC_HOSTS}" ]] || return 0
  for host in ${AEGIS_WEB_SYNC_HOSTS}; do
    log "Reverting frontend symlink to v${target_ver} on peer edge host ${AEGIS_WEB_SYNC_USER}@${host}..."
    ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "${AEGIS_WEB_SYNC_USER}@${host}" \
      "set -euo pipefail; if [[ -d '${AEGIS_WEB_ROOT}/releases/${target_ver}' ]]; then ln -sfn 'releases/${target_ver}' '${AEGIS_WEB_ROOT}/current.next' && mv -Tf '${AEGIS_WEB_ROOT}/current.next' '${AEGIS_WEB_ROOT}/current'; fi"
  done
}

deploy_web_atomic() {
  local target_ver="$1"
  local web_tar="$2"
  local release_dir="${AEGIS_WEB_ROOT}/releases/${target_ver}"
  local tmp_dir="${AEGIS_WEB_ROOT}/releases/.staging-${target_ver}-$$"

  mkdir -p "${AEGIS_WEB_ROOT}/releases"
  rm -rf "${tmp_dir}"
  mkdir -p "${tmp_dir}"
  tar -xzf "${web_tar}" -C "${tmp_dir}"

  # Preserve previous release's hashed JS/CSS chunks so open browser tabs never 404 before reload
  if [[ -L "${AEGIS_WEB_ROOT}/current" ]]; then
    local prev_dir
    prev_dir="$(readlink -f "${AEGIS_WEB_ROOT}/current" || true)"
    if [[ -n "${prev_dir}" && -d "${prev_dir}/static" ]]; then
      mkdir -p "${tmp_dir}/static"
      cp -rn "${prev_dir}/static/." "${tmp_dir}/static/" 2>/dev/null || true
    fi
  fi

  rm -rf "${release_dir}"
  mv "${tmp_dir}" "${release_dir}"

  # Atomic relative symlink swap (works inside bind-mounted parent dir with zero Nginx restart)
  ln -sfn "releases/${target_ver}" "${AEGIS_WEB_ROOT}/current.next"
  mv -Tf "${AEGIS_WEB_ROOT}/current.next" "${AEGIS_WEB_ROOT}/current"
  log "Frontend atomically switched to ${release_dir} (Nginx untouched)."
}

cmd_init_infra() {
  local infra_bundle="${1:-}"
  if [[ -n "${infra_bundle}" ]]; then
    [[ -f "${infra_bundle}" ]] || die "Infra offline bundle not found: ${infra_bundle}"
    CLEANUP_DIR="$(mktemp -d)"
    log "Loading air-gapped infrastructure images from ${infra_bundle}..."
    tar -xzf "${infra_bundle}" -C "${CLEANUP_DIR}"
    [[ -f "${CLEANUP_DIR}/infra-images.tar.gz" ]] || die "Invalid infra bundle: missing infra-images.tar.gz"
    docker load < "${CLEANUP_DIR}/infra-images.tar.gz"
  fi

  ensure_swarm_and_network
  mkdir -p "${AEGIS_WEB_ROOT}/releases/init" "${AEGIS_STATE_DIR}" "${AEGIS_BACKUP_DIR}"
  if [[ ! -e "${AEGIS_WEB_ROOT}/current" ]]; then
    echo '<html><body>AegisVision initializing...</body></html>' > "${AEGIS_WEB_ROOT}/releases/init/index.html"
    ln -sfn "releases/init" "${AEGIS_WEB_ROOT}/current"
  fi
  log "Deploying persistent infrastructure stack '${INFRA_STACK}'..."
  docker stack deploy --resolve-image never -c "${SWARM_DIR}/stack.infra.yml" "${INFRA_STACK}"

  log "Waiting for MinIO and Postgres to become healthy..."
  for _ in $(seq 1 30); do
    local pg_ok minio_ok
    pg_ok="$(docker ps -q --filter "name=${INFRA_STACK}_postgres" --filter "health=healthy" | head -n 1 || true)"
    minio_ok="$(docker ps -q --filter "name=${INFRA_STACK}_minio" --filter "health=healthy" | head -n 1 || true)"
    if [[ -n "${pg_ok}" && -n "${minio_ok}" ]]; then
      break
    fi
    sleep 2
  done

  if docker image inspect minio/mc:RELEASE.2025-04-16T18-13-26Z >/dev/null 2>&1 || docker pull minio/mc:RELEASE.2025-04-16T18-13-26Z >/dev/null 2>&1; then
    log "Ensuring MinIO bucket '${S3_BUCKET:-aegis-evidence}' and lifecycle rules..."
    docker run --rm --network "${SWARM_NET}" \
      -e "MINIO_ROOT_USER=${MINIO_ROOT_USER:-aegis}" \
      -e "MINIO_ROOT_PASSWORD=${MINIO_ROOT_PASSWORD:-aegis_minio_change_me}" \
      -e "S3_BUCKET=${S3_BUCKET:-aegis-evidence}" \
      -e "S3_IMAGES_RETENTION_DAYS=${S3_IMAGES_RETENTION_DAYS:-90}" \
      -e "S3_VIDEOS_RETENTION_DAYS=${S3_VIDEOS_RETENTION_DAYS:-30}" \
      --entrypoint /bin/sh \
      minio/mc:RELEASE.2025-04-16T18-13-26Z -ec '
        mc alias set local http://minio:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD"
        mc mb --ignore-existing "local/$S3_BUCKET"
        mc anonymous set none "local/$S3_BUCKET"
        EXISTING="$(mc ilm rule ls "local/$S3_BUCKET" 2>/dev/null || true)"
        case "$EXISTING" in *"images/"*) ;; *) mc ilm rule add --prefix "images/" --expire-days "$S3_IMAGES_RETENTION_DAYS" "local/$S3_BUCKET" ;; esac
        case "$EXISTING" in *"videos/"*) ;; *) mc ilm rule add --prefix "videos/" --expire-days "$S3_VIDEOS_RETENTION_DAYS" "local/$S3_BUCKET" ;; esac
      ' || log "Warning: MinIO bucket init returned non-zero (check credentials or retry)."
  fi
  log "Infrastructure stack deployed. Run './upgrade.sh <bundle.tar.gz>' to deploy application services."
}

cmd_upgrade() {
  local bundle="$1"
  [[ -f "${bundle}" ]] || die "Upgrade bundle not found: ${bundle}"

  ensure_swarm_and_network
  mkdir -p "${AEGIS_STATE_DIR}"

  CLEANUP_DIR="$(mktemp -d)"
  local work_dir="${CLEANUP_DIR}"

  log "Extracting upgrade bundle ${bundle}..."
  tar -xzf "${bundle}" -C "${work_dir}"
  [[ -f "${work_dir}/manifest.json" ]] || die "Invalid bundle: missing manifest.json"
  [[ -f "${work_dir}/images.tar.gz" ]] || die "Invalid bundle: missing images.tar.gz"
  [[ -f "${work_dir}/web-dist.tar.gz" ]] || die "Invalid bundle: missing web-dist.tar.gz"

  local target_ver expected_img_sha expected_web_sha actual_img_sha actual_web_sha
  target_ver="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${work_dir}/manifest.json" | head -n 1)"
  expected_img_sha="$(sed -n 's/.*"images.tar.gz"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${work_dir}/manifest.json" | head -n 1)"
  expected_web_sha="$(sed -n 's/.*"web-dist.tar.gz"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${work_dir}/manifest.json" | head -n 1)"

  [[ -n "${target_ver}" ]] || die "Could not parse version from manifest.json"

  actual_img_sha="$(sha256sum "${work_dir}/images.tar.gz" | awk '{print $1}')"
  actual_web_sha="$(sha256sum "${work_dir}/web-dist.tar.gz" | awk '{print $1}')"
  [[ "${actual_img_sha}" == "${expected_img_sha}" ]] || die "SHA256 mismatch for images.tar.gz"
  [[ "${actual_web_sha}" == "${expected_web_sha}" ]] || die "SHA256 mismatch for web-dist.tar.gz"
  log "Bundle verified: AegisVision v${target_ver}"

  local prev_ver=""
  if [[ -f "${STATE_FILE}" ]]; then
    # shellcheck disable=SC1090
    source "${STATE_FILE}"
    prev_ver="${CURRENT_VERSION:-}"
  fi

  log "Loading Go service images into local Docker daemon (zero impact on running services)..."
  docker load < "${work_dir}/images.tar.gz"
  push_images_to_registry "${target_ver}"

  backup_postgres "${prev_ver:-initial}-to-${target_ver}"
  run_db_migrate "${target_ver}"

  log "Rolling out application stack '${APP_STACK}' to v${target_ver} (order: start-first, ha=${AEGIS_HA_ENABLED})..."
  deploy_app_stack "${target_ver}"
  wait_stack_converged "${target_ver}" 180

  deploy_web_atomic "${target_ver}" "${work_dir}/web-dist.tar.gz"
  sync_web_to_peers "${target_ver}" "${work_dir}/web-dist.tar.gz"

  cat > "${STATE_FILE}" <<EOF
CURRENT_VERSION=${target_ver}
PREVIOUS_VERSION=${prev_ver}
UPDATED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
EOF

  if [[ -f "${ENV_FILE}" ]]; then
    if grep -q '^AEGIS_VERSION=' "${ENV_FILE}"; then
      sed -i "s/^AEGIS_VERSION=.*/AEGIS_VERSION=${target_ver}/" "${ENV_FILE}"
    else
      echo "AEGIS_VERSION=${target_ver}" >> "${ENV_FILE}"
    fi
  fi

  log "Upgrade to AegisVision v${target_ver} completed with zero downtime!"
}

cmd_rollback() {
  local requested_ver="${1:-}"
  local cur_ver=""
  local target_ver=""

  if [[ -f "${STATE_FILE}" ]]; then
    # shellcheck disable=SC1090
    source "${STATE_FILE}"
    cur_ver="${CURRENT_VERSION:-}"
    target_ver="${PREVIOUS_VERSION:-}"
  fi
  if [[ -n "${requested_ver}" ]]; then
    target_ver="${requested_ver}"
  fi
  [[ -n "${target_ver}" ]] || die "No target or previous version found; cannot rollback."

  docker image inspect "aegisvision/aegis-api:${target_ver}" >/dev/null 2>&1 || die "Local Docker image aegisvision/aegis-api:${target_ver} not found; cannot rollback to v${target_ver}."

  log "Rolling back AegisVision from v${cur_ver:-unknown} -> v${target_ver} (order: start-first, ha=${AEGIS_HA_ENABLED})..."
  deploy_app_stack "${target_ver}"
  wait_stack_converged "${target_ver}" 180

  local release_dir="${AEGIS_WEB_ROOT}/releases/${target_ver}"
  if [[ -d "${release_dir}" ]]; then
    ln -sfn "releases/${target_ver}" "${AEGIS_WEB_ROOT}/current.next"
    mv -Tf "${AEGIS_WEB_ROOT}/current.next" "${AEGIS_WEB_ROOT}/current"
    log "Frontend atomically reverted to ${release_dir}."
  else
    log "Warning: previous web release directory ${release_dir} not found; frontend symlink unchanged."
  fi
  rollback_web_on_peers "${target_ver}"

  cat > "${STATE_FILE}" <<EOF
CURRENT_VERSION=${target_ver}
PREVIOUS_VERSION=${cur_ver}
UPDATED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
EOF

  if [[ -f "${ENV_FILE}" ]]; then
    if grep -q '^AEGIS_VERSION=' "${ENV_FILE}"; then
      sed -i "s/^AEGIS_VERSION=.*/AEGIS_VERSION=${target_ver}/" "${ENV_FILE}"
    else
      echo "AEGIS_VERSION=${target_ver}" >> "${ENV_FILE}"
    fi
  fi
  log "Rollback to AegisVision v${target_ver} completed!"
}

case "${1:-}" in
  --init-infra)
    cmd_init_infra "${2:-}"
    ;;
  --rollback)
    cmd_rollback "${2:-}"
    ;;
  ""|-h|--help)
    echo "Usage:"
    echo "  $0 --init-infra [aegisvision-infra-offline.tar.gz]"
    echo "  $0 <aegisvision-X.Y.Z-upgrade.tar.gz>"
    echo "  $0 --rollback [target_version]"
    exit 0
    ;;
  *)
    cmd_upgrade "$1"
    ;;
esac
