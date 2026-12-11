package release

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const lockDirectory = "/var/tmp/.veyops-deployment-locks"
const parentGuard = `test ! -L /var/tmp && test -d /var/tmp && test "$(stat -c '%u:%a' -- /var/tmp)" = 0:1777`
const namespaceGuard = parentGuard + " || exit 76\n" + `test ! -L ` + lockDirectory + ` && test -d ` + lockDirectory + ` && test "$(stat -c '%u:%a' -- ` + lockDirectory + `)" = "$(id -u):700" || exit 76`

type LockRequest struct {
	ProjectID, ServiceID, EnvironmentID, RunID string
	Root                                       string
	Graph                                      bool
}
type LockPlan struct {
	Acquire  string   `json:"acquire"`
	Release  string   `json:"release"`
	Paths    []string `json:"paths"`
	Location string   `json:"location"`
}

var legacyRoot = regexp.MustCompile(`^/(opt|srv|home|tmp|var/www)/[A-Za-z0-9_./-]+$`)
var graphRoot = regexp.MustCompile(`^~?/.+/[a-z0-9][a-z0-9-]{0,62}/\.deployments/[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func shellPath(s string) string {
	quoted := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\"'\"'") + "'" }
	if tail, ok := strings.CutPrefix(s, "~/"); ok {
		return `"${HOME:?}"/` + quoted(tail)
	}
	return quoted(s)
}

// The host keeps both locks until a matching owner releases them. In particular,
// an uncertain SSH outcome must never remove a subsequent publisher's lock.
func PlanLock(req LockRequest) (LockPlan, error) {
	for _, id := range []string{req.ProjectID, req.ServiceID, req.EnvironmentID, req.RunID} {
		if len(id) != 36 || uuid.Validate(id) != nil {
			return LockPlan{}, Problem("发布锁标识无效")
		}
	}
	root := req.Root
	if path.Clean(root) != root || strings.IndexFunc(root, func(r rune) bool { return r < 32 || r == 127 }) >= 0 || !(legacyRoot.MatchString(root) || graphRoot.MatchString(root)) {
		return LockPlan{}, Problem("发布锁根目录无效")
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return LockPlan{}, err
	}
	token := shellPath(req.RunID + ":" + nonce.String())
	lockPath := func(kind, key string) string {
		return fmt.Sprintf("%s/%s-%x", lockDirectory, kind, sha256.Sum256([]byte(key)))
	}
	paths := []string{lockPath("scope", strings.Join([]string{req.ProjectID, req.ServiceID, req.EnvironmentID}, ":")), lockPath("path", root)}
	release := func(p string) string {
		return fmt.Sprintf(`if test ! -L %[1]s && test -d %[1]s && test "$(stat -c '%%u:%%a' -- %[1]s)" = "$(id -u):700" && test ! -L %[1]s/owner && test -f %[1]s/owner && test "$(cat -- %[1]s/owner)" = %[2]s; then rm -- %[1]s/owner && rmdir -- %[1]s; else exit 75; fi`, p, token)
	}
	scope, place := shellPath(paths[0]), shellPath(paths[1])
	acquire := []string{"set -eu", "umask 077", "if " + parentGuard + "; then mkdir -m 700 -- " + lockDirectory + " 2>/dev/null || :; fi", namespaceGuard,
		"test \"$(realpath -m -- " + shellPath(root) + ")\" = " + shellPath(root) + " || exit 76"}
	if req.Graph {
		parts := strings.Split(root, "/")
		for i := 2; i < len(parts); i++ {
			marker := shellPath(strings.Join(parts[:i], "/") + "/.veyops-managed")
			acquire = append(acquire, "test ! -e "+marker+" && test ! -L "+marker+" || exit 76")
		}
	}
	owned := func(p string) string { return "printf '%s' " + token + " > " + p + "/owner" }
	acquire = append(acquire, "mkdir -m 700 -- "+scope+" || exit 75", owned(scope), "if ! mkdir -m 700 -- "+place+"; then", release(scope), "exit 75", "fi", owned(place))
	return LockPlan{Acquire: strings.Join(acquire, "\n"), Release: strings.Join([]string{"set -eu", namespaceGuard, release(place), release(scope)}, "\n"), Paths: paths, Location: strings.Join(paths, "、")}, nil
}
