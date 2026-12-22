ARG GO_IMAGE=golang:1.27-bookworm
ARG NODE_IMAGE=node:24-trixie-slim
ARG VEYOPS_AI_AGENT_ENABLED=false

FROM ${GO_IMAGE} AS backend
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off
COPY go.mod go.sum ./
RUN --mount=type=secret,id=build_ca \
    if [ -s /run/secrets/build_ca ]; then export SSL_CERT_FILE=/run/secrets/build_ca; fi; \
    go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN go build -mod=readonly -trimpath -o /veyops ./cmd/veyops

FROM ${NODE_IMAGE} AS frontend
WORKDIR /src
COPY package.json package-lock.json ./
COPY apps/agent/package.json ./apps/agent/package.json
COPY apps/web/package.json ./apps/web/package.json
RUN --mount=type=secret,id=build_ca \
    if [ -s /run/secrets/build_ca ]; then export NODE_EXTRA_CA_CERTS=/run/secrets/build_ca; fi; \
    npm ci -w apps/agent -w apps/web --include-workspace-root --no-audit --no-fund
COPY apps/web ./apps/web
COPY apps/agent ./apps/agent
RUN npm run build -w apps/web -w apps/agent

FROM debian:trixie-slim AS runtime
ARG VEYOPS_POSTGRES_TOOLS=true
ENV NODE_ENV=production \
    HOST=0.0.0.0 \
    PORT=3000 \
    DATABASE_CLIENT=sqlite \
    DATABASE_PATH=/app/data/database/app.db \
    DATA_DIR=/app/data \
    TASK_EXECUTOR=go \
    WORKER_ENABLED=true \
    VEYOPS_AI_AGENT_ENABLED=false
WORKDIR /app
# Match the original installation's volume UID. Keep executables and static
# assets owned by root, with only the persistent data directory writable.
RUN case "$VEYOPS_POSTGRES_TOOLS" in true) pg=postgresql-client ;; false) pg= ;; *) exit 1 ;; esac \
    && apt-get update && apt-get install -y --no-install-recommends ca-certificates curl $pg \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1000 veyops && useradd --no-create-home --home-dir /app --uid 1000 --gid 1000 veyops \
    && install -d -o veyops -g veyops -m 0700 /app/data /app/data/database
COPY --from=backend /veyops /app/veyops
COPY --from=frontend /src/apps/web/dist /app/apps/web/dist
COPY --chmod=755 tools/go-wave7/start.sh /app/start.sh
USER veyops
EXPOSE 3000
HEALTHCHECK --interval=15s --timeout=5s --start-period=30s --retries=3 \
    CMD curl -fsS --max-time 4 "http://127.0.0.1:${PORT}/readyz/modules" > /dev/null || exit 1
CMD ["./start.sh"]

FROM runtime AS agent-true
USER root
RUN apt-get update && apt-get install -y --no-install-recommends libstdc++6 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=frontend /usr/local/bin/node /usr/local/bin/node
COPY --from=frontend /src/apps/agent/dist/*.js /app/apps/agent/dist/
ENV VEYOPS_AI_AGENT_ENABLED=true
USER veyops

FROM runtime AS agent-false

FROM agent-${VEYOPS_AI_AGENT_ENABLED} AS release
