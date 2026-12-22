#!/usr/bin/env bash
# Use a disposable checkout and PostgreSQL cluster. npm ci and the isolated
# compatibility build are prerequisites for the historical gateway tests.
set -euo pipefail
cd "$(dirname "$0")/../../.."
: "${VEYOPS_TEST_POSTGRES_URL:?Set a disposable PostgreSQL URL with CREATEDB}"
[[ "$(uname -s)" == Linux ]]
for command in go node npm git tar openssl pg_dump pg_restore psql cmp; do
  command -v "$command" >/dev/null
done
export VEYOPS_CHROMIUM_EXECUTABLE="${VEYOPS_CHROMIUM_EXECUTABLE:-/usr/bin/chromium}"
test -x "$VEYOPS_CHROMIUM_EXECUTABLE"
unset NODE_PATH ADMIN_PASSWORD ENCRYPTION_KEY DATABASE_CLIENT DATABASE_PATH DATABASE_URL DATA_DIR
unset VEYOPS_WSS_ADDR VEYOPS_WSS_CERT VEYOPS_WSS_KEY VEYOPS_NODE_SCREENSHOTS VEYOPS_TEST_AGENT_ENTRY
unset VEYOPS_PRESET VEYOPS_MODULES VEYOPS_MODULE_FILE WEB_DIST VEYOPS_TEST_WEB_DIST
export VEYOPS_AI_AGENT_ENABLED=false
node -e "require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core'); require('ssh2'); require('pg')"
umask 077
temp="$(mktemp -d)"
trap 'rm -rf -- "$temp"' EXIT
before=31f7fb25d821db3f67d9ba747b76bb9812505e2a
base=90e8a4043343e93e2d614c4962196eb4ef3a7507
for ref in "$before" "$base"; do
  git cat-file -e "$ref^{commit}" || { echo 'Full history required' >&2; exit 1; }
  mkdir "$temp/$ref"
  git archive "$ref" | tar -xf - -C "$temp/$ref"
  (cd "$temp/$ref" && go build -mod=readonly -o "$temp/veyops-$ref" ./cmd/veyops)
done
# Compare the actual working tree against every published file, including
# version 1 and the PostgreSQL object query. Later versions may only append.
git ls-tree -r --name-only "$base" -- internal/store/baseline internal/store/migrations > "$temp/frozen"
test -s "$temp/frozen"
while IFS= read -r file; do cmp "$temp/$base/$file" "$file"; done < "$temp/frozen"
git diff --exit-code "$base" -- internal/store/baseline 'internal/store/migrations/00[1-7]-*'
echo "PASS unchanged baseline and migration files $(wc -l < "$temp/frozen")"
export VEYOPS_BEFORE_NODE_BINARY="$temp/veyops-$before" VEYOPS_BASE_BINARY="$temp/veyops-$base"
export VEYOPS_BINARY="$PWD/artifacts/veyops" VEYOPS_NODE_BINARY="$PWD/artifacts/veyops"
export MQTT_LAB="$temp/mqttlab"
go build -mod=readonly -o "$MQTT_LAB" ./tools/platform/mqttlab
npm run build
go version
node --version
pg_dump --version
"$VEYOPS_CHROMIUM_EXECUTABLE" --version

# Exercise offline maintenance through the launcher as delivered. Never start
# the installed host. The Go binary and UI must match with and without Agent.
for agent in true false; do
  out="$temp/install-$agent"
  VEYOPS_PACKAGE_AGENT="$agent" bash tools/go-wave7/package.sh "$out"
  (cd "$out" && sha256sum -c ./*.sha256 && tar -xzf ./*.tar.gz)
  test "$(cat "$out/veyops/REVISION")" = "$(git rev-parse HEAD)"
  cmp "$VEYOPS_BINARY" "$out/veyops/veyops"
  cmp apps/web/dist/index.html "$out/veyops/apps/web/dist/index.html"
  test ! -e "$out/veyops/apps/api"
  if [[ "$agent" == true ]]; then
    test -s "$out/veyops/apps/agent/dist/worker.js"
    test -s "$out/veyops/apps/agent/dist/model.js"
  else
    test ! -e "$out/veyops/apps/agent"
  fi
  bash tools/go-wave7/offline-backup.sh "$out/veyops"
  echo "PASS archive release, guides and offline module restore (agent=$agent)"
done

# An absent test or a conditional skip cannot make the named recovery suite green.
cases=(
  RecoveryAfterProcessTermination FencingAndRecovery RecoveryFollowsEnabledTaskTypes
  RecoveryBeforeDispatchAndAfterTargetReceipt NodeWorkerRestart CommandBatchRecovery
  ModulePausesWithoutEventReplay ModuleReceiptOnlyDuringDrain ProjectOperationManualDeviceRevoked
  ProtectionScheduleRestart SlowConsumerIsolation EnqueueStopsOnReplayAndIncompleteNodeSet
  RoutingAndWorkspaceRecovery Migration RestoredBatchConstraint
  SQLiteMigrationLock InstallationBackup
  UpgradeNodeRegistry ApplicationBackup ApplicationBackupPaths
  StandaloneHandoff WSSDevices WSSNegotiation
  MQTTBoundary PropertyRuleContinuity EventFlowQueue
  ProjectOperationCall NodeWorkerAuthorization NativeTriggerSchedules
)
tests=$(IFS='|'; echo "${cases[*]}")
node tools/node-management/test-database.cjs go test -count=1 -race -p 2 -timeout 25m -v \
  -run "^Test($tests)$" ./internal/store ./internal/backup ./internal/control ./internal/bootstrap \
  ./internal/taskworker ./internal/flowruntime ./internal/devicesocket | tee "$temp/recovery.log"
if grep -q -- '--- SKIP:' "$temp/recovery.log"; then exit 1; fi
printf '%s\n' "${cases[@]}" | sort > "$temp/want"
sed -n 's/^--- PASS: Test\([a-zA-Z0-9]*\) .*/\1/p' "$temp/recovery.log" | sort > "$temp/have"
diff -u "$temp/want" "$temp/have"
echo "PASS recovery race suite $(wc -l < "$temp/have")"

# The legacy portal builds Kysely fixtures before Go adopts the test database.
# Exercise both sides of the delivery-status comparison, including authorization.
VEYOPS_TEST_DELIVERY_GATEWAY="$VEYOPS_BINARY" node tools/node-management/test-database.cjs \
  node --test --test-reporter=tap apps/api/dist/tests/portal.test.js | tee "$temp/portal.tap"
for driver in SQLite PostgreSQL; do
  grep -Eq "^ok [0-9]+ - $driver portal " "$temp/portal.tap"
done
grep -qx '# skipped 0' "$temp/portal.tap"
echo 'PASS portal delivery status on both databases'

node tools/node-management/examples.cjs
node tools/platform/recovery/upgrade.cjs
node tools/platform/upgrade-nodes.cjs
node tools/platform/recovery/interruption.cjs
node tools/platform/event-flows.cjs
node tools/platform/module-lifecycle.cjs
for db in sqlite postgres; do
  node tools/node-management/upgrade.cjs "$db"
done
echo 'PASS verified isolated upgrade, crash recovery and rollback on both databases'
