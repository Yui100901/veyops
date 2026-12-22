#!/usr/bin/env bash
set -euo pipefail
# Package the same native binary, UI and optional IPC worker exercised by CI.
: "${VEYOPS_BINARY:?set VEYOPS_BINARY to the compiled executable}"
: "${1:?pass the output directory}"
out=$(mkdir -p "$1" && cd "$1" && pwd)
revision=$(git rev-parse HEAD)
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
app="$stage/veyops"
mkdir -p "$app/apps/web"
install -m 755 "$VEYOPS_BINARY" "$app/veyops"
install -m 755 tools/go-wave7/start.sh "$app/start.sh"
install -m 644 docs/go-install.md "$app/README.md"
cp -R apps/web/dist "$app/apps/web/dist"
test -s "$app/apps/web/dist/index.html"
case "${VEYOPS_PACKAGE_AGENT:-true}" in
    true)
        mkdir -p "$app/apps/agent/dist"
        install -m 644 apps/agent/dist/{worker,model}.js "$app/apps/agent/dist/" ;;
    false) ;;
    *) echo 'VEYOPS_PACKAGE_AGENT must be true or false' >&2; exit 1 ;;
esac
install -m 644 docs/{BACKUP,go-install,node-upgrade,node-api,resource-access,modules,install-modules,monitor-only}.md "$app/"
echo "$revision" > "$app/REVISION"
archive="veyops-$(go env GOOS)-$(go env GOARCH)-${revision:0:12}.tar.gz"
tar -czf "$stage/$archive" -C "$stage" veyops
mv "$stage/$archive" "$out/"
(cd "$out" && sha256sum "$archive" > "$archive.sha256")
