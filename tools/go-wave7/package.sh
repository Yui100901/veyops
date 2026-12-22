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
cp -R apps/web/dist "$app/apps/web/dist"
test -s "$app/apps/web/dist/index.html"
case "${VEYOPS_PACKAGE_AGENT:-true}" in
    true)
        mkdir -p "$app/apps/agent/dist"
        install -m 644 apps/agent/dist/{worker,model}.js "$app/apps/agent/dist/" ;;
    false) ;;
    *) echo 'VEYOPS_PACKAGE_AGENT must be true or false' >&2; exit 1 ;;
esac
# Keep offline guides together, including the pages linked by the runbooks.
# Package only named, reviewed documents. Source links refer to this release.
guides=(
    go-install BACKUP install-modules modules module-map module-lifecycle monitor-only
    node-upgrade node-api node-endpoints node-properties node-acceptance
    device-messages device-wss mqtt resource-access resource-events resource-logs resource-references
    project-workspaces project-grants project-scenes project-operations flow-steps
    platform-upgrade platform-verification platform-acceptance legacy-validation
    builtin-execution-templates custom-execution-templates docker-engine-delivery
    go-agent-chat go-artifact-retention jenkins-migration jenkins-migration-pilot windows-build-readiness
    API RELEASES AI工具与权限 执行流交付 标识符与环境变量 用户使用手册
)
mkdir "$app/docs"
for guide in "${guides[@]}"; do
    sed "s@](\\.\\./@](https://github.com/Yui100901/veyops/blob/$revision/@g" \
        "docs/$guide.md" > "$app/docs/$guide.md"
done
# Preserve the original archive entry points and link into the complete set.
for guide in BACKUP go-install node-upgrade node-api resource-access modules install-modules monitor-only; do
    sed -E 's@\]\(([^/:#)]+\.md)([#)])@](docs/\1\2@g' "$app/docs/$guide.md" > "$app/$guide.md"
done
chmod 644 "$app"/*.md "$app/docs"/*.md
install -m 644 "$app/go-install.md" "$app/README.md"
# Fail packaging when a guide links to a missing page.
for directory in "$app" "$app/docs"; do
    while IFS= read -r link; do
        page=${link:2:-1}
        if [[ ! -s "$directory/$page" ]]; then
            echo "Missing packaged guide: $page" >&2
            exit 1
        fi
    done < <(grep -hoE '\]\([^:()#]+\.md[)#]' "$directory"/*.md | sort -u)
done
echo "$revision" > "$app/REVISION"
archive="veyops-$(go env GOOS)-$(go env GOARCH)-${revision:0:12}.tar.gz"
tar -czf "$stage/$archive" -C "$stage" veyops
mv "$stage/$archive" "$out/"
(cd "$out" && sha256sum "$archive" > "$archive.sha256")
