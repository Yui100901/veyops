#!/usr/bin/env bash
# Run against throwaway databases only. The PostgreSQL role needs CREATEDB.
set -euo pipefail
cd "$(dirname "$0")/../.."

if [[ -z "${VEYOPS_TEST_POSTGRES_URL:-}" ]]; then
  echo 'Set VEYOPS_TEST_POSTGRES_URL to a disposable PostgreSQL test cluster.' >&2
  exit 2
fi
if [[ "${1:-}" != --isolated ]]; then
  exec node tools/node-management/test-database.cjs bash tools/node-management/acceptance.sh --isolated
fi
for program in go node npm git tar pg_dump pg_restore openssl; do
  command -v "$program" >/dev/null
done
export VEYOPS_CHROMIUM_EXECUTABLE="${VEYOPS_CHROMIUM_EXECUTABLE:-/usr/bin/chromium}"
test -x "$VEYOPS_CHROMIUM_EXECUTABLE"
node -e "require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core'); require('pg'); require('ssh2')"
temp="$(mktemp -d)"
trap 'rm -rf -- "$temp"' EXIT
if [[ -z "${VEYOPS_BEFORE_NODE_BINARY:-}" ]]; then
  mkdir "$temp/old"
  git archive 31f7fb25d821db3f67d9ba747b76bb9812505e2a cmd internal go.mod go.sum | tar -x -C "$temp/old"
  (cd "$temp/old" && go build -o "$temp/previous" ./cmd/veyops)
  export VEYOPS_BEFORE_NODE_BINARY="$temp/previous"
fi
test -x "$VEYOPS_BEFORE_NODE_BINARY"
export VEYOPS_NODE_BINARY="$temp/current"
go build -o "$VEYOPS_NODE_BINARY" ./cmd/veyops
npm run build
npm run lint
go vet ./...
export VEYOPS_TEST_AGENT_ENTRY="$PWD/apps/agent/dist/worker.js"
export VEYOPS_TEST_WEB_DIST="$PWD/apps/web/dist"
export BROWSER_EXECUTABLE_PATH="$VEYOPS_CHROMIUM_EXECUTABLE"
export PLAYWRIGHT_MODULE="${VEYOPS_PLAYWRIGHT_MODULE:-playwright-core}"
go test -count=1 -timeout 20m -race ./internal/store ./internal/backup ./internal/taskworker ./internal/bootstrap ./internal/control \
  -run '^Test(Node.*|Migration|UpgradeNodeRegistry|ApplicationBackup.*|StandaloneHandoff|TaskHandoff|FencingAndRecovery|LegacyTriggerHandoff|AccessBoundaries|ReleaseProtection|GraphTargetBatches|FlowFeedbackBrowser)$'
export VEYOPS_BINARY="$VEYOPS_NODE_BINARY"
node tools/go-wave7/route-ownership.cjs "$temp/routes.json"
VEYOPS_TEST_MAINTENANCE_GATEWAY="$VEYOPS_BINARY" VEYOPS_TEST_DELIVERY_GATEWAY="$VEYOPS_BINARY" \
  VEYOPS_TEST_FLEET_GATEWAY="$VEYOPS_BINARY" VEYOPS_TEST_GRAPH_GATEWAY="$VEYOPS_BINARY" \
  VEYOPS_GRAPH_GO_BINARY="$VEYOPS_BINARY" VEYOPS_RELEASE_GO_BINARY="$VEYOPS_BINARY" \
  node --test --test-concurrency=1 apps/api/dist/tests/{maintenance-windows,portal,docker-fleet-requests,graph-execution-plan,target-batch-preview,graph-upstream-fanout,graph-runtime-parity,execution-graphs,simplified-flow-run}.test.js
node --test tools/acceptance/target-batch-preview.cjs
for name in editor directory fixed-groups gateways reports worker actions examples; do
  node "tools/node-management/$name.cjs"
done
for driver in sqlite postgres; do
  for graph in graph-authoring graph-run-detail graph-progress; do
    node "tools/go-wave7/$graph.cjs" "$driver"
  done
  node tools/node-management/upgrade.cjs "$driver"
done
