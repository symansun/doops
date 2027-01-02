# syntax=docker/dockerfile:1

FROM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS go-builder
ARG DOOPS_RELEASE_TAG=dev
ARG DOOPS_SOURCE_COMMIT=missing-source-commit
WORKDIR /src
COPY backend/agent ./agent
COPY backend/gateway ./gateway
COPY backend/tunnel-gateway ./tunnel-gateway
RUN mkdir -p /out \
  && (cd /src/gateway && CGO_ENABLED=0 go build \
    -ldflags "-X github.com/user/doops/agent/pkg/release.Version=${DOOPS_RELEASE_TAG} -X github.com/user/doops/agent/pkg/release.Commit=${DOOPS_SOURCE_COMMIT}" \
    -o /out/doops-gateway .) \
  && (cd /src/tunnel-gateway && CGO_ENABLED=0 go build \
    -o /out/tunnel-gateway ./cmd/tunnel-gateway)

FROM node:24-alpine AS deps
WORKDIR /app
ENV NEXT_TELEMETRY_DISABLED=1
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml web/.npmrc ./
RUN pnpm install --frozen-lockfile

FROM node:24-alpine AS builder
WORKDIR /app
ENV NEXT_TELEMETRY_DISABLED=1
RUN corepack enable
COPY --from=deps /app/node_modules ./node_modules
COPY web/app ./app
COPY web/components ./components
COPY web/lib ./lib
# The console reads its release log at build time (lib/server/changelog.ts).
COPY CHANGELOG.md ./CHANGELOG.md
# Blog articles are prerendered from blog/ at build time (lib/portal/blog.ts).
COPY blog ./blog
# Product documentation pages are prerendered from backend/docs/ (lib/portal/docs.ts).
COPY backend/docs ./backend/docs
COPY web/next.config.mjs web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml web/postcss.config.mjs web/tsconfig.json ./
RUN pnpm build

FROM node:24-alpine AS runner
WORKDIR /app
ENV NODE_ENV=production
ENV NEXT_TELEMETRY_DISABLED=1
ENV HOSTNAME=0.0.0.0
ENV PORT=3000

# Ensure system root CAs exist and strip build-time package managers (npm/corepack)
# that are unused by Next.js standalone at runtime.
RUN apk upgrade --no-cache \
  && apk add --no-cache ca-certificates \
  && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack \
            /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack

COPY --from=go-builder /out/doops-gateway /usr/local/bin/doops-gateway
COPY --from=go-builder /out/tunnel-gateway /usr/local/bin/tunnel-gateway
COPY --from=builder /app/.next/standalone ./
COPY --from=builder /app/.next/static ./.next/static
COPY web/public ./public
# The console prerenders the release log, but keep the file in the runtime image
# so a future dynamic /console keeps working with the same cwd contract.
COPY --from=builder /app/CHANGELOG.md ./CHANGELOG.md
# /blog/images/[...path] reads these files at request time (app/blog/images/route.ts),
# so the folder must exist next to server.js in the runtime image too.
COPY --from=builder /app/blog ./blog
COPY --from=builder /app/backend/docs ./backend/docs

USER node
EXPOSE 3000
CMD ["node", "server.js"]
