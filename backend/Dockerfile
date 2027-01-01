ARG DOOPS_AGENT_BASE_IMAGE=invalid.invalid/doops-agent-base-image-must-be-specified
ARG DO_AGENT_IMAGE=invalid.invalid/doagent-image-must-be-specified
ARG DO_AGENT_RUNTIME_IMAGE=invalid.invalid/doagent-image-must-be-specified
ARG DO_AGENT_VERSION
ARG DO_AGENT_REVISION
ARG DO_AGENT_INDEX_DIGEST
ARG DO_AGENT_PLATFORM
ARG DO_AGENT_PLATFORM_DIGEST
ARG DOOPS_RELEASE_TAG=dev
ARG DOOPS_SOURCE_COMMIT=missing-source-commit

# Stage 1: Build the Agent. The Gateway runs on its own host and ships as a
# release asset, so it is not part of the image every target pulls.
FROM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS builder
ARG TARGETARCH
ARG DOOPS_RELEASE_TAG
ARG DOOPS_SOURCE_COMMIT
ARG K8S_MCP_VERSION=v0.2.0
ARG K8S_MCP_SHA256_AMD64=cac9b4475bc94d2ba40041b9c1fc828459ad8bbc77c8b1d3804f4ed6a3ef2e61
ARG K8S_MCP_SHA256_ARM64=72b1c54c4781d291451daac7bde86b1aa3a1a6754563f4e0531e875c593f3705
USER root
WORKDIR /app
COPY backend /app
COPY skills/agent /app/agent-skills
COPY backend/agent/internal/server/app-deploy/SKILL.md /app/agent-skills/app-deploy/SKILL.md
COPY plugins/dosql/SKILL.md /app/agent-skills/dosql/SKILL.md
COPY plugins/dosql/mcp/server.py /app/agent-skills/dosql/mcp/server.py
COPY plugins/dosql/scripts /app/agent-skills/dosql/scripts
WORKDIR /app/agent
RUN CGO_ENABLED=0 go build \
    -ldflags "-X github.com/user/doops/agent/pkg/release.Version=${DOOPS_RELEASE_TAG} -X github.com/user/doops/agent/pkg/release.Commit=${DOOPS_SOURCE_COMMIT}" \
    -o /app/doops-agent ./cmd/agent \
    && CGO_ENABLED=0 go build -o /app/doops-shell ./cmd/doops-shell \
    && (cd /app/tunnel-gateway && CGO_ENABLED=0 go build -o /app/tunnel-agent ./cmd/tunnel-agent) \
    && (cd /app/dosql-engine && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${DOOPS_RELEASE_TAG} -X main.commit=${DOOPS_SOURCE_COMMIT}" -o /app/dosql-engine-bin ./cmd/dosql-engine) \
    && apk add --no-cache ca-certificates curl \
    && arch="${TARGETARCH:-amd64}" \
    && case "$arch" in \
         amd64) expected_sha="${K8S_MCP_SHA256_AMD64}" ;; \
         arm64) expected_sha="${K8S_MCP_SHA256_ARM64}" ;; \
         *) echo "unsupported TARGETARCH: $arch" >&2; exit 1 ;; \
       esac \
    && curl -fsSL "https://github.com/containers/kubernetes-mcp-server/releases/download/${K8S_MCP_VERSION}/kubernetes-mcp-server-linux-${arch}" \
       -o /app/kubernetes-mcp-server \
    && echo "${expected_sha}  /app/kubernetes-mcp-server" | sha256sum -c - \
    && chmod 0755 /app/kubernetes-mcp-server

FROM ${DO_AGENT_RUNTIME_IMAGE} AS doagent-runtime

# Stage 2: Lightweight app image.
# The base image owns sandbox/doagent/buildkit/system packages. This layer only
# changes when doops code, skills, docs, or entrypoints change.
FROM ${DOOPS_AGENT_BASE_IMAGE}
ARG DOOPS_AGENT_BASE_IMAGE
ARG DO_AGENT_IMAGE
ARG DO_AGENT_VERSION
ARG DO_AGENT_REVISION
ARG DO_AGENT_INDEX_DIGEST
ARG DO_AGENT_PLATFORM
ARG DO_AGENT_PLATFORM_DIGEST
ARG DOOPS_RELEASE_TAG
ARG DOOPS_SOURCE_COMMIT
LABEL org.opencontainers.image.base.name="${DOOPS_AGENT_BASE_IMAGE}"
LABEL org.l8ai.doagent.image="${DO_AGENT_IMAGE}"
LABEL org.l8ai.doagent.version="${DO_AGENT_VERSION}"
LABEL org.l8ai.doagent.revision="${DO_AGENT_REVISION}"
LABEL org.l8ai.doagent.index.digest="${DO_AGENT_INDEX_DIGEST}"
LABEL org.l8ai.doagent.platform="${DO_AGENT_PLATFORM}"
LABEL org.l8ai.doagent.platform.digest="${DO_AGENT_PLATFORM_DIGEST}"

ENV LANG=C.UTF-8 \
    LC_CTYPE=C.UTF-8

COPY --from=builder /app/doops-agent /app/doops-agent
COPY --from=builder /app/doops-shell /app/doops-shell
COPY --from=builder /app/tunnel-agent /usr/local/bin/tunnel-agent
COPY --from=builder /app/dosql-engine-bin /usr/local/bin/dosql-engine
COPY --from=builder /app/kubernetes-mcp-server /usr/local/bin/kubernetes-mcp-server
COPY --from=builder /app/agent/config/kubernetes-mcp-server.toml /app/config/kubernetes-mcp-server.toml
COPY --from=doagent-runtime /usr/local/bin/do-agent /usr/local/bin/do-agent
COPY --from=builder /app/agent-skills /app/skills
COPY --from=builder /app/agent/agent-entrypoint.sh /app/agent-entrypoint.sh
COPY --from=builder /app/agent/sandbox-entrypoint.sh /app/sandbox-entrypoint.sh
COPY --from=builder /app/agent/configure_kubeconfig.py /app/configure_kubeconfig.py
COPY --from=builder /app/agent/adopt_agent.py /app/adopt_agent.py
COPY --from=builder /app/deploy /app/deploy
COPY --from=builder /app/README.md /app/self-docs/README.md
COPY --from=builder /app/docs /app/self-docs/docs
# 评审记录是开发过程材料，不随镜像进入 Agent 可读的知识面。
RUN rm -rf /app/self-docs/docs/reviews

RUN chmod +x /app/agent-entrypoint.sh /app/sandbox-entrypoint.sh \
    && /app/doops-shell -c 'test -n "$BASH_VERSION"' \
    && /app/doops-shell --argv kubectl version --client=true \
    && /usr/local/bin/kubernetes-mcp-server --version \
    && test -x /usr/local/bin/tunnel-agent \
    && /usr/local/bin/dosql-engine --version \
    && /usr/local/bin/dosql-engine self-check >/dev/null \
    && chmod +x /app/skills/dosql/scripts/dosql-read /app/skills/dosql/scripts/dosql-apply /app/skills/dosql/scripts/inspect.sh /app/skills/dosql/scripts/dosql_exec.py /app/skills/dosql/mcp/server.py \
    && test -x /app/skills/dosql/scripts/dosql-read \
    && test -x /app/skills/dosql/scripts/dosql-apply \
    && /app/skills/k8s/scripts/cluster-overview --help >/dev/null \
    && /app/skills/k8s/scripts/pod-logs --help >/dev/null \
    && /app/skills/k8s/scripts/workload-status --help >/dev/null \
    && /app/skills/k8s/scripts/release-status --help >/dev/null \
    && /app/doops-agent -help >/dev/null \
    && test "$(/app/doops-agent -version)" = "release=${DOOPS_RELEASE_TAG} commit=${DOOPS_SOURCE_COMMIT}" \
    && ! test -e /app/doops-gateway \
    && test "$(/usr/local/bin/do-agent --version)" = "do-agent ${DO_AGENT_VERSION}" \
    && /usr/local/bin/do-agent --help >/dev/null \
    && buildctl --version \
    && python3 -c 'import yaml' \
    && node --check /app/skills/dosecurity/scripts/dosecurity_plan.mjs \
    && node --check /app/skills/dosecurity/scripts/dosecurity_contract.mjs \
    && helm version --short \
    && ssh -V \
    && ! command -v sshd >/dev/null 2>&1

ENTRYPOINT ["/app/sandbox-entrypoint.sh"]
