#!/usr/bin/env bash
# Exercise the extracted package from a different working directory. The
# launcher must never start an HTTP host or a worker for a maintenance call.
set -euo pipefail
: "${1:?pass the extracted veyops directory}"
app=$(cd "$1" && pwd)
for guide in platform-upgrade platform-verification install-modules device-messages mqtt device-wss; do
    test -s "$app/docs/$guide.md"
done
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd "$tmp"
unset DATABASE_PATH VEYOPS_PRESET VEYOPS_MODULES VEYOPS_MODULE_FILE
export DATA_DIR="$tmp/source" DATABASE_CLIENT=sqlite
export WORKER_ENABLED=false TASK_EXECUTOR=ts WEB_DIST="$tmp/no-ui"
export ENCRYPTION_KEY
ENCRYPTION_KEY=$(openssl rand -hex 32)
"$app/start.sh" modules install --preset monitor > installed.json
"$app/start.sh" modules check > selection.json
test ! -e "$DATA_DIR/database/app.db"
DATABASE_PATH="$DATA_DIR/database/app.db" "$app/veyops" migrate
mkdir "$DATA_DIR/logs"
printf '%s\n' 'offline fixture' > "$DATA_DIR/logs/marker"
"$app/start.sh" backup create bundle > created.json
"$app/start.sh" backup verify bundle > verified.json
cmp created.json verified.json
export DATA_DIR="$tmp/restored"
if ENCRYPTION_KEY=$(openssl rand -hex 32) "$app/start.sh" backup restore bundle 2> error; then
    echo 'Restore accepted a different encryption key' >&2
    exit 1
fi
test ! -e "$DATA_DIR/database/app.db"
"$app/start.sh" backup restore bundle > restored.json
cmp verified.json restored.json
cmp source/logs/marker restored/logs/marker
cmp source/modules.json restored/modules.json
"$app/start.sh" modules check > recovered.json
cmp selection.json recovered.json
test -s "$DATA_DIR/database/app.db"
"$app/start.sh" check-standalone
if "$app/start.sh" backup restore bundle 2> error; then
    echo 'Restore accepted an occupied database' >&2
    exit 1
fi
