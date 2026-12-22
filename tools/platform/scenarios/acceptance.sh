#!/usr/bin/env bash
# Run from a disposable Linux checkout. Each host gets new secrets, data and
# databases. No test may use the supplied PostgreSQL maintenance DB as its app DB.
set -euo pipefail
cd "$(dirname "$0")/../../.."
: "${VEYOPS_TEST_POSTGRES_URL:?Set a disposable PostgreSQL URL with CREATEDB}"
[[ "$(uname -s)" == Linux ]]
for command in go node npm git openssl tar realpath flock; do
  command -v "$command" >/dev/null
done
export VEYOPS_CHROMIUM_EXECUTABLE="${VEYOPS_CHROMIUM_EXECUTABLE:-/usr/bin/chromium}"
test -x "$VEYOPS_CHROMIUM_EXECUTABLE"
node -e "require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core'); require('ssh2'); require('pg')"
# Never inherit a live module manifest, callback address or worker settings.
unset DATABASE_URL DATABASE_PATH DATA_DIR VEYOPS_MODULE_FILE VEYOPS_PRESET VEYOPS_MODULES
unset VEYOPS_WSS_ADDR VEYOPS_WSS_CERT VEYOPS_WSS_KEY VEYOPS_NODE_SCREENSHOTS
export VEYOPS_AI_AGENT_ENABLED=false
umask 077
mkdir -p artifacts
VEYOPS_SCENARIO_DIR="$(mktemp -d "$PWD/artifacts/scenarios-XXXXXXXX")"
export VEYOPS_SCENARIO_DIR
echo "Evidence $VEYOPS_SCENARIO_DIR"
temp="$(mktemp -d)"
trap 'rm -rf -- "$temp"' EXIT
export MQTT_LAB="$temp/mqttlab" WSS_CLIENT="$temp/wssclient"
export VEYOPS_BINARY="$PWD/artifacts/veyops" VEYOPS_NODE_BINARY="$PWD/artifacts/veyops"
go build -o "$MQTT_LAB" ./tools/platform/mqttlab
go build -o "$WSS_CLIENT" ./tools/platform/wssclient
npm run build

# The report check below requires all four delivery files even if Git or a
# database is unavailable and Go would otherwise skip a subtest.
node tools/node-management/test-database.cjs go test -count=1 -v -timeout 15m \
  -run '^TestPlatformDelivery$' ./internal/control
node tools/platform/scenarios/ssh.cjs
node tools/platform/monitor.mjs
node tools/platform/scenarios/room.cjs
node tools/platform/scenarios/clients.cjs
node tools/platform/scenarios/check.cjs
