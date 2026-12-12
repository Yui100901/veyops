package release

import (
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
)

// LinkProbe checks ownership and both namespaces but never takes or
// releases a lock. The response is restricted to a known UUID or "NONE",
// the lock state and the physical directory for SDK-side verification.
func LinkProbe(req LockRequest) (string, error) {
	locks, err := PlanLock(req)
	if err != nil {
		return "", err
	}
	owner := strings.Join([]string{req.ProjectID, req.ServiceID, req.EnvironmentID}, ":")
	return fmt.Sprintf(`set -eu
root=%s
parent=%s
%s || exit 76
if test -e %[4]s || test -L %[4]s; then
  %s
fi
lock_status() {
  if test ! -e %[6]s && test ! -L %[6]s && test ! -e %[7]s && test ! -L %[7]s; then printf CLEAR; else printf HELD; fi
}
before=$(lock_status)
test ! -L "$root" && test "$(realpath -m -- "$root")" = "$root" || exit 76
test -d "$parent" && test -x "$parent" || exit 76
if test -e "$root"; then
 test -d "$root" && test -x "$root" || exit 76
 test ! -L "$root/.veyops-managed" && test -f "$root/.veyops-managed" || exit 76
 test "$(stat -c '%%s' -- "$root/.veyops-managed")" = "%[8]d"
 test "$(cat -- "$root/.veyops-managed")" = %[9]s
fi
current="$root/current"
if test -L "$current"; then
 link=$(readlink -- "$current")
 case "$link" in releases/*) ;; *) exit 76 ;; esac
 version=${link#releases/}
 test "${#version}" -eq 36
 case "$version" in *[!a-fA-F0-9-]*) exit 76 ;; esac
 test -d "$root/$link" && test "$(realpath -e -- "$root/$link")" = "$root/$link" || exit 76
 test "$(readlink -- "$current")" = "$link"
else
 test ! -e "$current" && test ! -L "$current" || exit 76
 version=NONE
fi
test "$before" = "$(lock_status)"
printf '%%s\n%%s\n%%s\n' "$version" "$before" "$root"`, shellPath(req.Root), shellPath(path.Dir(req.Root)), parentGuard, lockDirectory, namespaceGuard, shellPath(locks.Paths[0]), shellPath(locks.Paths[1]), len(owner), shellPath(owner)), nil
}

type LinkState struct {
	Version, Root string
	Held          bool
}

func ParseLinkState(root, raw string) (LinkState, error) {
	invalid := Problem("无法确认发布位置和锁状态")
	if len(raw) > 8192 || strings.ContainsAny(raw, "\x00\r") || !strings.HasSuffix(raw, "\n") {
		return LinkState{}, invalid
	}
	fields := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if len(fields) != 3 || fields[1] != "HELD" && fields[1] != "CLEAR" || fields[0] != "NONE" && (len(fields[0]) != 36 || uuid.Validate(fields[0]) != nil) {
		return LinkState{}, invalid
	}
	actual := fields[2]
	if !path.IsAbs(actual) || path.Clean(actual) != actual || actual == "/" || root != actual && (!strings.HasPrefix(root, "~/") || !strings.HasSuffix(actual, root[1:])) {
		return LinkState{}, invalid
	}
	return LinkState{Version: fields[0], Held: fields[1] == "HELD", Root: actual}, nil
}
