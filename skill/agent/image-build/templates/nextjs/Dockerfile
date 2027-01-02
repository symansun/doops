# syntax=docker/dockerfile:1
ARG NODE_VERSION=24
FROM node:${NODE_VERSION}-bookworm-slim AS build
WORKDIR /app
ENV NEXT_TELEMETRY_DISABLED=1
COPY package.json package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY . .
RUN mkdir -p public && npm run build && test -s .next/standalone/server.js

FROM node:${NODE_VERSION}-bookworm-slim AS runtime
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=8080
COPY --from=build /app/public/ ./public/
COPY --from=build --chown=1000:1000 /app/.next/standalone/ ./
COPY --from=build /app/.next/static/ ./.next/static/
USER 1000:1000
EXPOSE 8080
CMD ["node", "server.js"]
