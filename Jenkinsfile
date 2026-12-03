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

    parameters {
        booleanParam(
            name: 'PACK_UPGRADE',
            defaultValue: false,
            description: 'Build and archive air-gapped upgrade bundle (aegisvision-<VERSION>-upgrade.tar.gz)'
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
    }

    environment {
        CACHE_ROOT = '/var/jenkins_home/cache/aegisvision'
    }

    stages {
        stage('Checkout & Metadata') {
            steps {
                checkout scm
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
docker run --rm -i \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/backend" \
  -e "CGO_ENABLED=0" \
  -e "GOPROXY=${GOPROXY_URL}" \
  -e "GOMODCACHE=${CACHE_ROOT}/gomod" \
  -e "GOCACHE=${CACHE_ROOT}/gocache" \
  -e "APP_VERSION=${APP_VERSION}" \
  -e "GIT_SHORT_SHA=${GIT_SHORT_SHA}" \
  golang:1.26-alpine sh -s <<'EOF'
set -euo pipefail
go test ./...
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X aegisvision/backend/internal/version.Version=${APP_VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_SHORT_SHA} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}"
for svc in aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher aegis-agent aegis-updater; do
  go build -trimpath -ldflags="${LDFLAGS}" -o /tmp/${svc} ./cmd/${svc}
  /tmp/${svc} -version
done
EOF
'''
                    }
                }

                stage('Web Typecheck, Test & Build') {
                    steps {
                        sh '''
set -euo pipefail
mkdir -p "${CACHE_ROOT}/pnpm-store"
docker run --rm -i \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/web" \
  -e "HOME=/tmp" \
  -e "COREPACK_HOME=/tmp/corepack" \
  -e "VITE_APP_VERSION=${APP_VERSION}" \
  -e "VITE_GIT_COMMIT=${GIT_SHORT_SHA}" \
  node:22-alpine sh -s <<'EOF'
set -euo pipefail
corepack enable && corepack prepare pnpm@10 --activate
pnpm config set store-dir /var/jenkins_home/cache/aegisvision/pnpm-store
pnpm install --frozen-lockfile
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
mkdir -p "${CACHE_ROOT}"
docker run --rm -i \
  --volumes-from "$(hostname)" \
  -u "$(id -u):$(id -g)" \
  -w "${WORKSPACE}/runtime/unified-runtime" \
  -e "PIP_INDEX_URL=${PIP_INDEX_URL}" \
  -e "CACHE_ROOT=${CACHE_ROOT}" \
  python:3.11-slim bash -s <<'EOF'
set -euo pipefail
VENV="${CACHE_ROOT}/runtime-venv"
if [ ! -x "${VENV}/bin/pytest" ]; then
  python3 -m venv "${VENV}"
  "${VENV}/bin/pip" install --upgrade pip
fi
"${VENV}/bin/pip" install -q -r requirements-base.txt pytest
"${VENV}/bin/pip" install -q --no-deps -e .
"${VENV}/bin/pytest" tests -v
EOF
'''
                    }
                }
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
GOPROXY="${GOPROXY_URL}" ./deploy/scripts/pack-upgrade.sh --version "${APP_VERSION}" --out-dir dist-upgrade
'''
                archiveArtifacts artifacts: 'dist-upgrade/aegisvision-*-upgrade.tar.gz', fingerprint: true
            }
        }
    }
}
