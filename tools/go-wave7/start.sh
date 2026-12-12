#!/bin/sh
# Shared entrypoint for the extracted archive and the standalone container.
set -eu
umask 077
cd "$(dirname "$0")"

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

# Refuse split-worker configurations BEFORE opening or upgrading a database.
[ "${WORKER_ENABLED:-true}" = true ] && [ "${TASK_EXECUTOR:-go}" = go ] ||
    fail 'Stop the old worker and remove WORKER_ENABLED=false or TASK_EXECUTOR=ts before switching to Go.'
case ",${COMPOSE_PROFILES:-}," in
    *,split-worker,*) fail 'Remove the legacy split-worker profile after draining its worker.' ;;
esac
[ -n "${ENCRYPTION_KEY:-}" ] && [ "${#ENCRYPTION_KEY}" = 64 ] || fail 'ENCRYPTION_KEY must be 64 hex characters'
case "$ENCRYPTION_KEY" in
    *[!a-fA-F0-9]*) fail 'ENCRYPTION_KEY must be 64 hex characters' ;;
esac
case "${DATABASE_CLIENT:-sqlite}" in
    sqlite) ;;
    postgres) [ -n "${DATABASE_URL:-}" ] || fail 'DATABASE_URL required for postgres' ;;
    *) fail 'DATABASE_CLIENT must be sqlite or postgres' ;;
esac
export NODE_ENV=production WORKER_ENABLED=true TASK_EXECUTOR=go
export DATA_DIR="${DATA_DIR:-$PWD/data}"
export DATABASE_PATH="${DATABASE_PATH:-$DATA_DIR/database/app.db}"
export WEB_DIST="${WEB_DIST:-$PWD/apps/web/dist}"
export VEYOPS_AI_AGENT_ENABLED="${VEYOPS_AI_AGENT_ENABLED:-false}"
[ -s "$WEB_DIST/index.html" ] || fail 'React bundle missing from WEB_DIST'
case "$VEYOPS_AI_AGENT_ENABLED" in
    true)
        if ! command -v node >/dev/null 2>&1 || [ ! -r "${VEYOPS_AI_AGENT_ENTRY:-apps/agent/dist/worker.js}" ]; then
            echo 'Optional Node Agent unavailable. Starting Go with AI disabled.' >&2
            export VEYOPS_AI_AGENT_ENABLED=false
        fi ;;
    false) ;;
    *) fail 'VEYOPS_AI_AGENT_ENABLED must be true or false' ;;
esac
./veyops migrate
exec ./veyops serve --standalone
