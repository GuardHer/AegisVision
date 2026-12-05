# Multi-stage pure Go Dockerfile (CGO_ENABLED=0) for all 5 platform Go services.
# Usage:
#   docker build -f deploy/docker/Dockerfile.go \
#     --build-arg SERVICE=aegis-api \
#     --build-arg AEGIS_VERSION=0.1.0 \
#     --build-arg GIT_COMMIT=abc1234 \
#     --build-arg BUILD_TIME=2026-12-03T06:00:00Z \
#     -t aegisvision/aegis-api:0.1.0 .

ARG DOCKER_REGISTRY_MIRROR=
FROM ${DOCKER_REGISTRY_MIRROR}golang:1.26-alpine AS builder

ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}
ENV GOTOOLCHAIN=local
ENV CGO_ENABLED=0

WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./

ARG SERVICE=aegis-api
ARG AEGIS_VERSION=0.1.0
ARG GIT_COMMIT=dev
ARG BUILD_TIME=unknown
RUN go build -trimpath \
    -ldflags="-s -w -X aegisvision/backend/internal/version.Version=${AEGIS_VERSION} -X aegisvision/backend/internal/version.GitCommit=${GIT_COMMIT} -X aegisvision/backend/internal/version.BuildTime=${BUILD_TIME}" \
    -o /out/service ./cmd/${SERVICE}

FROM ${DOCKER_REGISTRY_MIRROR}alpine:3.23 AS runtime

ARG INSTALL_FFMPEG=false
ARG ALPINE_MIRROR=mirrors.aliyun.com
RUN if [ -n "${ALPINE_MIRROR}" ]; then sed -i "s|dl-cdn.alpinelinux.org|${ALPINE_MIRROR}|g" /etc/apk/repositories; fi && \
    apk add --no-cache ca-certificates tzdata && \
    if [ "${INSTALL_FFMPEG}" = "true" ]; then apk add --no-cache ffmpeg; fi && \
    adduser -D -u 10001 aegis

ARG AEGIS_VERSION=0.1.0
LABEL org.opencontainers.image.title="AegisVision" \
      org.opencontainers.image.version="${AEGIS_VERSION}"

WORKDIR /app
COPY --from=builder /out/service /app/service
USER aegis

ENTRYPOINT ["/app/service"]
