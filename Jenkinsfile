// AegisVision Main Repository CI/CD Pipeline (Git-host agnostic, Docker-out-of-Docker compatible)
// Runs Pure Go tests/builds, Web typecheck/unit/build, Unified Runtime pytest, and optional
// air-gapped upgrade bundle packaging (`aegisvision-<VERSION>-upgrade.tar.gz`).

pipeline {
    agent any

    options {
        timestamps()
        disableConcurrentBuilds()
        buildDiscarder(logRotator(numToKeepStr: '20', artifactNumToKeepStr: '10'))
    }

    triggers {
        pollSCM('H/5 * * * *')
    }

    parameters {
        booleanParam(
            name: 'PACK_INSTALLER',
            defaultValue: false,
            description: 'Build and archive full source-free offline platform installer (aegisvision-<VERSION>-platform-installer-linux-amd64.tar.gz)'
        )
        booleanParam(
            name: 'PACK_INFRA',
            defaultValue: false,
            description: 'Build and archive air-gapped infrastructure bootstrap bundle (aegisvision-infra-offline.tar.gz)'
        )
        booleanParam(
            name: 'PACK_UPGRADE',
            defaultValue: false,
            description: 'Build and archive air-gapped platform upgrade bundle (aegisvision-<VERSION>-upgrade.tar.gz)'
        )
        booleanParam(
            name: 'PACK_AGENT',
            defaultValue: false,
            description: 'Build and archive compute-node offline bundle (aegisvision-agent-<VERSION>-<cpu|gpu>.tar.gz)'
        )
        choice(
            name: 'AGENT_VARIANT',
            choices: ['cpu', 'gpu'],
            description: 'Compute-node runtime variant when PACK_AGENT is enabled'
        )
        string(
            name: 'VERSION_OVERRIDE',
            defaultValue: '',
            description: 'Optional version override (leave blank to read root VERSION file)'
        )
        string(
            name: 'GOPROXY_URL',
            defaultValue: 'https://goproxy.cn,direct',
            description: 'Go module proxy URL'
        )
        string(
            name: 'PIP_INDEX_URL',
            defaultValue: 'https://pypi.tuna.tsinghua.edu.cn/simple',
            description: 'Python PyPI mirror URL'
        )
        string(
            name: 'NPM_REGISTRY_URL',
            defaultValue: 'https://registry.npmmirror.com',
            description: 'npm / Corepack / pnpm registry mirror URL'
        )
        string(
            name: 'ALPINE_MIRROR',
            defaultValue: 'mirrors.aliyun.com',
            description: 'Alpine apk mirror host (leave blank for upstream dl-cdn.alpinelinux.org)'
        )
        string(
            name: 'APT_MIRROR',
            defaultValue: 'mirrors.tuna.tsinghua.edu.cn',
            description: 'Debian/Ubuntu apt mirror host (leave blank for upstream)'
        )
        string(
            name: 'DOCKER_REGISTRY_MIRROR',
            defaultValue: 'docker.1ms.run',
            description: 'Docker registry mirror prefix (used only when image is missing locally, with fallback to default registry; leave blank to use host daemon.json)'
        )
    }

    environment {
        CACHE_ROOT = '/var/jenkins_home/cache/aegisvision'
    }

    stages {
        stage('Checkout & Metadata') {
            steps {
                checkout scm
                sh 'git submodule update --init --recursive'
                script {
                    def ver = params.VERSION_OVERRIDE?.trim()
                    if (!ver) {
                        ver = readFile('VERSION').trim()
                    }
                    env.APP_VERSION = ver
                    env.GIT_SHORT_SHA = sh(script: 'git rev-parse --short HEAD', returnStdout: true).trim()
                    currentBuild.displayName = "#${env.BUILD_NUMBER} v${env.APP_VERSION} (${env.GIT_SHORT_SHA})"
                }
            }
        }

        stage('Quality Gates') {
            parallel {
                stage('Go Backend Test & Build') {
                    steps {
                        sh '''
set -euo pipefail
mkdir -p "${CACHE_ROOT}/gomod" "${CACHE_ROOT}/gocache"
IMG="golang:1.26-alpine"
MIRROR="${DOCKER_REGISTRY_MIRROR:-}"
if [ -n "${MIRROR}" ] && [ "${MIRROR%/}" = "${MIRROR}" ]; then MIRROR="${MIRROR}/"; fi
if ! docker image inspect "${IMG}" >/dev/null 2>&1 && [ -n "${MIRROR}" ]; then
  if docker pull "${MIRROR}${IMG}"; then docker tag "${MIRROR}${IMG}" "${IMG}"; fi
fi
PULL_FLAG=""
if docker image inspect "${IMG}" >/dev/null 2>&1; then PULL_FLAG="--pull=never"; fi
docker run --rm -i ${PULL_FLAG} \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/backend" \
  -e "CGO_ENABLED=0" \
  -e "GOPROXY=${GOPROXY_URL}" \
  -e "GOMODCACHE=${CACHE_ROOT}/gomod" \
  -e "GOCACHE=${CACHE_ROOT}/gocache" \
  -e "APP_VERSION=${APP_VERSION}" \
  -e "GIT_SHORT_SHA=${GIT_SHORT_SHA}" \
  "${IMG}" sh -s <<'EOF'
set -euo pipefail
go test ./...
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X aegisvision/backend/internal/version.Version=${APP_VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_SHORT_SHA} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}"
for svc in aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher aegis-agent aegis-updater aegisctl; do
  go build -trimpath -ldflags="${LDFLAGS}" -o /tmp/${svc} ./cmd/${svc}
  /tmp/${svc} -version
done
mkdir -p ../dist-bin
for svc in aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher aegis-agent aegisctl aegis-updater; do
  cp -f /tmp/${svc} ../dist-bin/${svc}
done
chmod 0755 ../dist-bin/*
EOF
'''
                    }
                }

                stage('Web Typecheck, Test & Build') {
                    steps {
                        sh '''
set -euo pipefail
mkdir -p "${CACHE_ROOT}/pnpm-store" "${CACHE_ROOT}/corepack"
IMG="node:22-alpine"
MIRROR="${DOCKER_REGISTRY_MIRROR:-}"
if [ -n "${MIRROR}" ] && [ "${MIRROR%/}" = "${MIRROR}" ]; then MIRROR="${MIRROR}/"; fi
if ! docker image inspect "${IMG}" >/dev/null 2>&1 && [ -n "${MIRROR}" ]; then
  if docker pull "${MIRROR}${IMG}"; then docker tag "${MIRROR}${IMG}" "${IMG}"; fi
fi
PULL_FLAG=""
if docker image inspect "${IMG}" >/dev/null 2>&1; then PULL_FLAG="--pull=never"; fi
docker run --rm -i ${PULL_FLAG} \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/web" \
  -e "HOME=/tmp" \
  -e "COREPACK_HOME=${CACHE_ROOT}/corepack" \
  -e "COREPACK_NPM_REGISTRY=${NPM_REGISTRY_URL}" \
  -e "npm_config_registry=${NPM_REGISTRY_URL}" \
  -e "NPM_REGISTRY_URL=${NPM_REGISTRY_URL}" \
  -e "VITE_APP_VERSION=${APP_VERSION}" \
  -e "VITE_GIT_COMMIT=${GIT_SHORT_SHA}" \
  "${IMG}" sh -s <<'EOF'
set -euo pipefail
mkdir -p /tmp/bin
export PATH="/tmp/bin:$PATH"
corepack enable --install-directory /tmp/bin
corepack prepare pnpm@10 --activate
pnpm config set store-dir /var/jenkins_home/cache/aegisvision/pnpm-store
pnpm config set registry "${NPM_REGISTRY_URL}"
pnpm install --frozen-lockfile --prefer-offline
pnpm typecheck
pnpm test:unit
pnpm build
cat dist/version.json
EOF
'''
                    }
                }

                stage('Python Unified Runtime Tests') {
                    steps {
                        sh '''
set -euo pipefail
mkdir -p "${CACHE_ROOT}/pip"
IMG="python:3.11-slim"
MIRROR="${DOCKER_REGISTRY_MIRROR:-}"
if [ -n "${MIRROR}" ] && [ "${MIRROR%/}" = "${MIRROR}" ]; then MIRROR="${MIRROR}/"; fi
if ! docker image inspect "${IMG}" >/dev/null 2>&1 && [ -n "${MIRROR}" ]; then
  if docker pull "${MIRROR}${IMG}"; then docker tag "${MIRROR}${IMG}" "${IMG}"; fi
fi
PULL_FLAG=""
if docker image inspect "${IMG}" >/dev/null 2>&1; then PULL_FLAG="--pull=never"; fi
docker run --rm -i ${PULL_FLAG} \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/runtime/unified-runtime" \
  -e "PIP_INDEX_URL=${PIP_INDEX_URL}" \
  -e "PIP_CACHE_DIR=${CACHE_ROOT}/pip" \
  -e "CACHE_ROOT=${CACHE_ROOT}" \
  "${IMG}" bash -s <<'EOF'
set -euo pipefail
VENV="${CACHE_ROOT}/runtime-venv"
if [ ! -x "${VENV}/bin/pytest" ]; then
  python3 -m venv "${VENV}"
  "${VENV}/bin/pip" install -q -r requirements-base.txt pytest
  "${VENV}/bin/pip" install -q --no-deps -e .
fi
"${VENV}/bin/pytest" tests -v
EOF
'''
                    }
                }
            }
        }

        stage('Pack Air-Gapped Infra Bundle') {
            when {
                expression { params.PACK_INFRA == true }
            }
            steps {
                sh '''
set -euo pipefail
rm -rf dist-infra
DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR}" ./deploy/scripts/pack-infra-offline.sh --out-dir dist-infra
(cd dist-infra && sha256sum *.tar.gz > SHA256SUMS.txt)
'''
                archiveArtifacts artifacts: 'dist-infra/aegisvision-infra-offline.tar.gz,dist-infra/SHA256SUMS.txt', fingerprint: true
            }
        }

        stage('Pack Air-Gapped Upgrade Bundle') {
            when {
                expression { params.PACK_UPGRADE == true }
            }
            steps {
                sh '''
set -euo pipefail
rm -rf dist-upgrade
GOPROXY="${GOPROXY_URL}" \
NPM_REGISTRY="${NPM_REGISTRY_URL}" \
ALPINE_MIRROR="${ALPINE_MIRROR}" \
DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR}" \
  ./deploy/scripts/pack-upgrade.sh --version "${APP_VERSION}" --out-dir dist-upgrade --bin-dir dist-bin --web-dist-dir web/dist
(cd dist-upgrade && sha256sum *.tar.gz > SHA256SUMS.txt)
'''
                archiveArtifacts artifacts: 'dist-upgrade/aegisvision-*-upgrade.tar.gz,dist-upgrade/SHA256SUMS.txt', fingerprint: true
            }
        }

        stage('Pack Compute-Node Bundle') {
            when {
                expression { params.PACK_AGENT == true }
            }
            steps {
                sh '''
set -euo pipefail
rm -rf dist-agent
mkdir -p dist-agent
GOPROXY="${GOPROXY_URL}" \
PIP_INDEX_URL="${PIP_INDEX_URL}" \
ALPINE_MIRROR="${ALPINE_MIRROR}" \
APT_MIRROR="${APT_MIRROR}" \
DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR}" \
  ./deploy/scripts/pack-agent.sh --version "${APP_VERSION}" --"${AGENT_VARIANT}" --out-dir dist-agent --bin-dir dist-bin
(cd dist-agent && sha256sum *.tar.gz > SHA256SUMS.txt)
'''
                archiveArtifacts artifacts: 'dist-agent/aegisvision-agent-*.tar.gz,dist-agent/SHA256SUMS.txt', fingerprint: true
            }
        }

        stage('Pack Air-Gapped Platform Installer') {
            when {
                expression { params.PACK_INSTALLER == true }
            }
            steps {
                sh '''#!/usr/bin/env bash
set -euo pipefail
rm -rf dist-installer
mkdir -p dist-installer
set -- --version "${APP_VERSION}" --out-dir dist-installer --bin-dir dist-bin --web-dist-dir web/dist
if [ -f "dist-infra/aegisvision-infra-offline.tar.gz" ]; then
  set -- "$@" --infra-bundle "dist-infra/aegisvision-infra-offline.tar.gz"
fi
if [ -f "dist-upgrade/aegisvision-${APP_VERSION}-upgrade.tar.gz" ]; then
  set -- "$@" --upgrade-bundle "dist-upgrade/aegisvision-${APP_VERSION}-upgrade.tar.gz"
fi
GOPROXY="${GOPROXY_URL}" \
NPM_REGISTRY="${NPM_REGISTRY_URL}" \
ALPINE_MIRROR="${ALPINE_MIRROR}" \
DOCKER_REGISTRY_MIRROR="${DOCKER_REGISTRY_MIRROR}" \
  bash ./deploy/scripts/pack-installer.sh "$@"
(cd dist-installer && sha256sum *.tar.gz > SHA256SUMS.txt)
'''
                archiveArtifacts artifacts: 'dist-installer/aegisvision-*-platform-installer-linux-amd64.tar.gz,dist-installer/SHA256SUMS.txt', fingerprint: true
            }
        }
    }
}
