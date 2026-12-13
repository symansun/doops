# syntax=docker/dockerfile:1
FROM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
ARG ALPINE_MIRROR=https://mirrors.tencent.com/alpine
ARG GOPROXY=https://goproxy.cn,direct
RUN sed -i "s#[a-z]*://dl-cdn.alpinelinux.org/alpine#${ALPINE_MIRROR}#g" /etc/apk/repositories
WORKDIR /src
ENV GOPROXY=${GOPROXY}
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/tunnel-gateway ./cmd/tunnel-gateway \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/tunnel-agent ./cmd/tunnel-agent

FROM alpine:3.19
ARG ALPINE_MIRROR=https://mirrors.tencent.com/alpine
ARG SOURCE_REVISION=unknown
ARG RELEASE_VERSION=dev
LABEL org.opencontainers.image.title="agentcloud-tunnel-gateway" \
      org.opencontainers.image.description="Unified L4/L7 Multiplexed Reverse Tunnel Component Service (AgentCloud Preview + DoOps Edge)" \
      org.opencontainers.image.source="https://cnb.cool/l8ai/agentcloud" \
      org.opencontainers.image.version="${RELEASE_VERSION}" \
      org.opencontainers.image.revision="${SOURCE_REVISION}"
RUN sed -i "s#[a-z]*://dl-cdn.alpinelinux.org/alpine#${ALPINE_MIRROR}#g" /etc/apk/repositories
RUN apk add --no-cache ca-certificates wget \
  && adduser -D -u 1000 -g 1000 app \
  && mkdir -p /app \
  && chown -R 1000:1000 /app
WORKDIR /app
COPY --from=build --chown=1000:1000 /out/tunnel-gateway /app/tunnel-gateway
COPY --from=build --chown=1000:1000 /out/tunnel-agent /app/tunnel-agent
USER 1000
EXPOSE 8095
HEALTHCHECK --interval=15s --timeout=5s --start-period=5s --retries=3 \
  CMD env -u http_proxy -u HTTP_PROXY wget -qO- http://127.0.0.1:8095/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/app/tunnel-gateway"]
