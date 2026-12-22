#!/usr/bin/env bash
# Smoke-test only a disposable Compose project. Never read developer .env or data.
set -euo pipefail
cd "$(dirname "$0")/../.."
project="veyops-test-$(openssl rand -hex 8)"
export ENCRYPTION_KEY=$(openssl rand -hex 32)
export ADMIN_PASSWORD=$(openssl rand -hex 16)
export DATABASE_CLIENT=sqlite DATABASE_URL= COOKIE_SECURE=false
export WORKER_ENABLED=true TASK_EXECUTOR=go COMPOSE_PROFILES= PORT=3000
export VEYOPS_IMAGE="$project:local"
export VEYOPS_PRESET=full VEYOPS_MODULE_FILE= VEYOPS_MODULES= VEYOPS_POSTGRES_TOOLS=true
compose=(docker compose --env-file /dev/null --project-name "$project" -f docker-compose.yml)
if [ -n "${VEYOPS_BUILD_CA:-}" ]; then
  compose+=(-f tools/go-wave7/build-ca.yml)
fi
cleanup() {
  "${compose[@]}" down -v --rmi local
  if docker image inspect "$VEYOPS_IMAGE" >/dev/null 2>&1; then
    docker image rm "$VEYOPS_IMAGE" > /dev/null
  fi
}
trap cleanup EXIT
for mode in false true; do
  export VEYOPS_AI_AGENT_ENABLED="$mode"
  "${compose[@]}" up --build --detach --wait --wait-timeout 120
  "${compose[@]}" exec -T veyops sh -ec '
    test "$(id -u)" = 1000
    test ! -e /run/secrets/build_ca
    test ! -e /app/node_modules
    test ! -e /app/apps/api
    test -s /app/data/database/app.db
    test -s /app/apps/web/dist/index.html
    pg_dump --version
    pg_restore --version
    if [ "$VEYOPS_AI_AGENT_ENABLED" = false ]; then
      if command -v node >/dev/null; then exit 1; fi
      test ! -e /app/apps/agent
    else
      node --version
      echo "{\"version\":2,\"type\":\"invoke\",\"token\":\"probe\",\"options\":{\"providerHost\":\"localhost\",\"hasTools\":false,\"requireTool\":false}}" |
        node /app/apps/agent/dist/worker.js --stdio | grep -q "\"type\":\"request\""
    fi'
  curl -fsS --max-time 5 http://127.0.0.1:3000/ | grep -q '/assets/'
  curl -fsS --max-time 5 http://127.0.0.1:3000/readyz/worker | grep -q '"ready":true'
  curl -fsS --max-time 5 http://127.0.0.1:3000/readyz/modules | grep -q '"ready":true'
  printf '{"username":"root","password":"%s"}' "$ADMIN_PASSWORD" |
    curl -fsS --max-time 10 -H 'Origin: http://127.0.0.1:3000' -H 'Content-Type: application/json' \
      --data-binary @- -o /dev/null http://127.0.0.1:3000/api/v1/auth/login
done

# Retain the same SQLite volume. Materialise the monitoring preset once and
# validate the reduced runtime image independently of environment overrides.
export VEYOPS_POSTGRES_TOOLS=false VEYOPS_AI_AGENT_ENABLED=false VEYOPS_PRESET=
"${compose[@]}" stop veyops
"${compose[@]}" build veyops
"${compose[@]}" run --rm --no-deps veyops ./start.sh modules install --preset monitor
"${compose[@]}" up --detach --wait --wait-timeout 120
"${compose[@]}" exec -T veyops sh -ec '
    if command -v pg_dump || command -v node; then exit 1; fi
    test ! -e /app/apps/agent
    test ! -e /run/secrets/build_ca
    test -s /app/data/modules.json
    ./start.sh modules check >/dev/null'
curl -fsS --max-time 5 http://127.0.0.1:3000/readyz/modules | grep -q '"enabled":9'
