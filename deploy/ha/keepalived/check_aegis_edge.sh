#!/usr/bin/env bash
# Keepalived VRRP healthcheck script for AegisVision Edge/Platform nodes.
# Exits 0 when local Nginx HTTP endpoint and Docker daemon are healthy; non-zero triggers VIP failover.

set -euo pipefail

NGINX_HTTP_PORT="${NGINX_HTTP_PORT:-80}"

# Verify local Nginx serves the AegisVision entry point within 2s
if ! curl -fsS --max-time 2 "http://127.0.0.1:${NGINX_HTTP_PORT}/" >/dev/null 2>&1; then
  exit 1
fi

# Verify Docker daemon is responsive and Swarm node is active
if command -v docker >/dev/null 2>&1; then
  if [[ "$(docker info --format '{{.Swarm.LocalNodeState}}' 2>/dev/null || echo inactive)" != "active" ]]; then
    exit 1
  fi
fi

exit 0
