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
compose=(docker compose --env-file /dev/null --project-name "$project" -f docker-compose.yml)
cleanup() {
  "${compose[@]}" down -v --rmi local
  docker image rm "$VEYOPS_IMAGE" > /dev/null || true
}
trap cleanup EXIT
for mode in false true; do
  export VEYOPS_AI_AGENT_ENABLED="$mode"
  "${compose[@]}" up --build --detach --wait --wait-timeout 120
  "${compose[@]}" exec -T veyops sh -ec '
    test "$(id -u)" = 1000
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
  printf '{"username":"root","password":"%s"}' "$ADMIN_PASSWORD" |
    curl -fsS --max-time 10 -H 'Origin: http://127.0.0.1:3000' -H 'Content-Type: application/json' \
      --data-binary @- -o /dev/null http://127.0.0.1:3000/api/v1/auth/login
done
