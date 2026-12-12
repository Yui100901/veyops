package taskworker

import (
	"crypto/hmac"
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/Yui100901/veyops/internal/secrets"
)

// A retained V1 work directory is mutable. It has a separate ownership
// capability and inode lock, and only its exportable subset may be staged.
// Independent snapshots use a different manifest and must never take this path.
type retainedWorkspace struct {
	RunID        string   `json:"runId"`
	ProjectSlug  string   `json:"projectSlug"`
	TargetRoot   string   `json:"targetRoot,omitempty"`
	ExcludePaths []string `json:"excludePaths,omitempty"`
}

func (w *retainedWorkspace) valid(vault *secrets.Vault, p GraphPhysical, run string) bool {
	root := strings.TrimPrefix(w.TargetRoot, "~")
	if p.Kind != "DIRECTORY" || p.Collection != "WORK_DIRECTORY" || p.SnapshotMode != "" || p.SnapshotRun != "" ||
		p.RelativePath != "" && p.RelativePath != "." || !validPathID(run) || w.RunID != run || !canvasSlug.MatchString(w.ProjectSlug) ||
		!path.IsAbs(root) || root == "/" || path.Clean(root) != root || len(root) > 512 || strings.ContainsFunc(root, unicode.IsControl) ||
		!hmac.Equal([]byte(p.Token), []byte(vault.RemoteWorkspaceOwner(run, w.ProjectSlug, p.ServerID, w.TargetRoot))) {
		return false
	}
	expected := path.Join(root, w.ProjectSlug, run)
	if root == w.TargetRoot && p.Path != expected || root != w.TargetRoot && !strings.HasSuffix(p.Path, expected) {
		return false
	}
	for _, e := range w.ExcludePaths {
		if e == "" || e == "." || e == ".." || path.IsAbs(e) || strings.HasPrefix(e, "../") || path.Clean(e) != e || strings.ContainsFunc(e, unicode.IsControl) {
			return false
		}
	}
	return true
}

func (w *retainedWorkspace) export(p GraphPhysical) string {
	var b strings.Builder
	fmt.Fprintf(&b, "workspace=%s\ncontrol=%s\nowner=%s\n", canvasQuote(p.Path), canvasQuote(path.Join(path.Dir(p.Path), ".runs", w.RunID)), canvasQuote(p.Token))
	if strings.HasPrefix(w.TargetRoot, "~/") {
		fmt.Fprintf(&b, `[[ "$workspace" == "$(realpath -e -- "$HOME")"%s ]] || exit 45
`, canvasQuote(path.Join(w.TargetRoot[1:], w.ProjectSlug, w.RunID)))
	}
	escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]")
	b.WriteString("excludes=(")
	for _, e := range w.ExcludePaths {
		b.WriteString(" " + canvasQuote("./"+escape.Replace(e)))
	}
	fmt.Fprintf(&b, `)
retained_workspace_identity
[[ "$(workspace_digest)" == %s:%d ]]
cd -P -- "$workspace"
workspace_entries -print0 | tar --null --no-recursion --hard-dereference -T - -czf -
`, p.Digest, p.Bytes)
	return b.String()
}
