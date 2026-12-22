#!/bin/sh
# Shared entrypoint for the extracted archive and the standalone container.
set -eu
umask 077
caller_dir=$PWD
cd "$(dirname "$0")"

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

positive_bounded() {
    case "$1" in
        ''|*[!0-9]*) return 1 ;;
    esac
    [ "$1" -gt 0 ] && [ "$1" -le "$2" ]
}

# Planning and validating the local module manifest never opens the database.
if [ "${1:-}" = modules ]; then
    exec ./veyops "$@"
fi

[ -n "${ENCRYPTION_KEY:-}" ] && [ "${#ENCRYPTION_KEY}" = 64 ] || fail 'ENCRYPTION_KEY must be 64 hex characters'
case "$ENCRYPTION_KEY" in
    *[!a-fA-F0-9]*) fail 'ENCRYPTION_KEY must be 64 hex characters' ;;
esac
export NODE_ENV=production
export DATA_DIR="${DATA_DIR:-$PWD/data}"
export DATABASE_PATH="${DATABASE_PATH:-$DATA_DIR/database/app.db}"
case "${DATABASE_CLIENT:-sqlite}" in
    sqlite) [ "$DATABASE_PATH" != ':memory:' ] || fail 'DATABASE_PATH must select a persistent SQLite database' ;;
    postgres) [ -n "${DATABASE_URL:-}" ] || fail 'DATABASE_URL required for postgres' ;;
    *) fail 'DATABASE_CLIENT must be sqlite or postgres' ;;
esac

# Offline operations use the same location defaults, but must never migrate,
# seed an account, start schedulers or claim restored tasks.
if [ "$#" -gt 0 ]; then
    if [ "$#" -eq 1 ] && [ "$1" = check-standalone ]; then
        exec ./veyops check-standalone
    fi
    usage='Usage: start.sh [check-standalone | backup create|verify|restore DIRECTORY]'
    [ "$#" -eq 3 ] && [ "$1" = backup ] && [ -n "$3" ] || fail "$usage"
    case "$2" in
        create|verify|restore) ;;
        *) fail "$usage" ;;
    esac
    case "$3" in
        /*) bundle=$3 ;;
        *) bundle=$caller_dir/$3 ;;
    esac
    exec ./veyops backup "$2" "$bundle"
fi

# Refuse conflicting worker and listening configurations before upgrading.
[ "${WORKER_ENABLED:-true}" = true ] && [ "${TASK_EXECUTOR:-go}" = go ] ||
    fail 'Stop the old worker and remove WORKER_ENABLED=false or TASK_EXECUTOR=ts before switching to Go.'
case ",$(printf '%s' "${COMPOSE_PROFILES:-}" | tr -d '[:space:]')," in
    *,split-worker,*) fail 'Remove the legacy split-worker profile after draining its worker.' ;;
esac
positive_bounded "${PORT:-3000}" 65535 || fail 'Invalid PORT'
positive_bounded "${GO_WORKER_MAX_JOBS:-${WORKER_CONCURRENCY:-4}}" 100 || fail 'Invalid GO_WORKER_MAX_JOBS or WORKER_CONCURRENCY'
case "${COOKIE_SECURE:-false}" in
    true|false) ;;
    *) fail 'COOKIE_SECURE must be true or false' ;;
esac
export WORKER_ENABLED=true TASK_EXECUTOR=go
export WEB_DIST="${WEB_DIST:-$PWD/apps/web/dist}"
export VEYOPS_AI_AGENT_ENABLED="${VEYOPS_AI_AGENT_ENABLED:-false}"
[ -s "$WEB_DIST/index.html" ] || fail 'React bundle missing from WEB_DIST'
case "$VEYOPS_AI_AGENT_ENABLED" in
    true)
        if ! command -v node >/dev/null 2>&1 || [ ! -r "${VEYOPS_AI_AGENT_ENTRY:-apps/agent/dist/worker.js}" ] ||
            { [ -z "${VEYOPS_AI_AGENT_ENTRY:-}" ] && [ ! -r apps/agent/dist/model.js ]; }; then
            echo 'Optional Node Agent unavailable. Starting Go with AI disabled.' >&2
            export VEYOPS_AI_AGENT_ENABLED=false
        fi ;;
    false) ;;
    *) fail 'VEYOPS_AI_AGENT_ENABLED must be true or false' ;;
esac
./veyops modules check >/dev/null
./veyops migrate
exec ./veyops serve --standalone
