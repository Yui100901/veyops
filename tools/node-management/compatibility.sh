#!/usr/bin/env bash
# Called after the Web, TS reference and Go binaries have been built.
set -euo pipefail
cd "$(dirname "$0")/../.."
export NODE_PATH="$PWD/apps/api/node_modules"
: "${VEYOPS_BINARY:?Set VEYOPS_BINARY to the Go executable}"
: "${VEYOPS_TEST_POSTGRES_URL:?Use a dedicated PostgreSQL test database}"

# Each test creates its own SQLite database or PostgreSQL schema. The reference
# fixtures are local and synthetic, including the mock provider and SSH peers.
export VEYOPS_TEST_MAINTENANCE_GATEWAY="$VEYOPS_BINARY"
export VEYOPS_TEST_DELIVERY_GATEWAY="$VEYOPS_BINARY"
export VEYOPS_TEST_FLEET_GATEWAY="$VEYOPS_BINARY"
export VEYOPS_TEST_GRAPH_GATEWAY="$VEYOPS_BINARY"
export VEYOPS_GRAPH_GO_BINARY="$VEYOPS_BINARY"
export VEYOPS_RELEASE_GO_BINARY="$VEYOPS_BINARY"
tests=(
  maintenance-windows portal docker-fleet-requests graph-execution-plan
  target-batch-preview graph-upstream-fanout graph-runtime-parity
  execution-graphs simplified-flow-run
)
files=()
for name in "${tests[@]}"; do
  files+=("apps/api/dist/tests/$name.test.js")
done
node --test --test-concurrency=1 "${files[@]}"
node --test tools/acceptance/target-batch-preview.cjs

# Restrict model integration to the local provider fixtures.
VEYOPS_TEST_FAILURE_GATEWAY="$VEYOPS_BINARY" VEYOPS_AGENT_GO_BINARY="$VEYOPS_BINARY" \
  node --test --test-concurrency=1 \
  --test-name-pattern='^failure handling|^PostgreSQL failure|OpenAI wire|expired model grant|provider credential echoed|provider key without|Go tool receipts|chat lease|deleting a conversation|an approval already consumed' \
  apps/api/dist/tests/{ai,ai-failure-handling}.test.js
VEYOPS_TEST_PROPOSAL_GATEWAY="$VEYOPS_BINARY" VEYOPS_TEST_PROTECTION_GATEWAY="$VEYOPS_BINARY" \
  node --test --test-concurrency=1 apps/api/dist/tests/{ai-image-permissions,service-protection}.test.js
VEYOPS_GIT_SOURCE_GO_BINARY="$VEYOPS_BINARY" VEYOPS_GIT_SOURCE_BROWSER=1 \
  node --test apps/api/dist/tests/git-sources.test.js

export VEYOPS_CONFIG_WORKER_BINARY="$VEYOPS_BINARY"
node tools/acceptance/config-file-distribution-browser.cjs
for driver in sqlite postgres; do
  node tools/go-wave3/commands.cjs "$driver" --worker-handoff
  node tools/go-wave3/commands.cjs "$driver"
done
