package control

import (
	"crypto/hmac"
	_ "embed"
	"errors"
	"net"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/Yui100901/veyops/internal/transport"
	"github.com/Yui100901/veyops/internal/workspace"
)

//go:embed artifact_verify.sh
var artifactVerificationScript string

// Reconstruct the expected root and validate its ownership token locally.
// The SSH command is constant. Dynamic shell values go through shellArgument.
func (q *request) artifactScript(ev artifactEvidence) (string, error) {
	p, t := ev.Physical, ev.Host
	file, owner := field(p, "path"), field(p, "ownerToken")
	invalid := errors.New("invalid artifact location")
	if q.api.Vault == nil || t.ID == "" || t.ID != p["serverId"] || t.Fingerprint == "" || t.Fingerprint != p["hostKeyFingerprint"] || !path.IsAbs(file) || path.Clean(file) != file || strings.ContainsFunc(file, unicode.IsControl) || !targetDigest.MatchString(owner) {
		return "", invalid
	}
	head := "set -euo pipefail\nowner=" + shellArgument(owner) + "\n"
	if w := obj(p["workspace"]); w != nil {
		run, slug, root := field(w, "runId"), field(w, "projectSlug"), field(w, "targetRoot")
		if !catalogRunID.MatchString(run) || !resourceSlug.MatchString(slug) || !validSetting("targetWorkspaceRoot", root) || p["kind"] != "DIRECTORY" || ev.Row["graph_run_id"] != nil && ev.Row["graph_run_id"] != run {
			return "", invalid
		}
		suffix := "/" + slug + "/" + run
		if strings.HasPrefix(root, "~/") {
			if !strings.HasSuffix(file, root[1:]+suffix) {
				return "", invalid
			}
		} else if file != root+suffix {
			return "", invalid
		}
		if !hmac.Equal([]byte(owner), []byte(q.api.Vault.RemoteWorkspaceOwner(run, slug, t.ID, root))) {
			return "", invalid
		}
		head += "mode=workspace\nworkspace=" + shellArgument(file) + "\ncontrol=" + shellArgument(path.Join(path.Dir(file), ".runs", run)) + "\n"
		if strings.HasPrefix(root, "~/") {
			head += "[[ \"$workspace\" == \"$(realpath -e -- \"$HOME\")\"" + shellArgument(root[1:]+suffix) + " ]] || exit 45\n"
		}
		var excludes []string
		escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]")
		if w["excludePaths"] != nil && items(w["excludePaths"]) == nil {
			return "", invalid
		}
		for _, v := range items(w["excludePaths"]) {
			s, ok := v.(string)
			if !ok || s == "" || s == "." || s == ".." || strings.HasPrefix(s, "../") || path.Clean(s) != s || path.IsAbs(s) || strings.ContainsFunc(s, unicode.IsControl) {
				return "", invalid
			}
			excludes = append(excludes, shellArgument("./"+escape.Replace(s)))
		}
		head += "excludes=(" + strings.Join(excludes, " ") + ")\n"
	} else {
		instance := path.Base(path.Dir(file))
		if !catalogRunID.MatchString(instance) || !strings.HasSuffix(file, "/.veyops/artifacts/"+instance+"/payload") || !hmac.Equal([]byte(owner), []byte(q.api.Vault.ArtifactOwner(t.ID, instance))) {
			return "", invalid
		}
		links := "no"
		if p["kind"] == "DIRECTORY" && p["collection"] == "WORK_DIRECTORY" && p["sourceRelativePath"] == "." && catalogRunID.MatchString(field(p, "snapshotRunId")) && p["snapshotMode"] == "FULL" {
			links = "yes"
		}
		head += "mode=slot\nkind=" + shellArgument(field(p, "kind")) + "\ninstance=" + shellArgument(instance) + "\nexpected=" + shellArgument(file) + "\nlinks=" + links + "\n"
	}
	return head + workspace.RemoteDigest() + strings.ReplaceAll(artifactVerificationScript, "\r\n", "\n"), nil
}

func (q *request) probeRemoteArtifact(ev artifactEvidence, receipt string) artifactCheck {
	script, err := q.artifactScript(ev)
	if err != nil {
		return artifactChanged
	}
	t := ev.Host
	release, err := q.api.Connections.Acquire(q.Context(), net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return artifactUnknown
	}
	defer release()
	output := logBuffer{max: 256}
	err = q.withDockerSSH(q.Context(), t, func(conn *transport.SSHClient) error {
		session, err := conn.NewSession()
		if err != nil {
			return err
		}
		defer session.Close()
		session.Stdin = strings.NewReader(script)
		session.Stdout = &output
		return session.Run("bash -s")
	})
	if err != nil {
		var exit interface{ ExitStatus() int }
		if errors.As(err, &exit) {
			switch exit.ExitStatus() {
			case 44:
				return artifactMissing
			case 45:
				return artifactChanged
			}
		}
		return artifactUnknown
	}
	digest, n, ok := strings.Cut(output.b.String(), ":")
	if !ok || !targetDigest.MatchString(digest) {
		return artifactUnknown
	}
	if size, err := strconv.ParseUint(n, 10, 53); err != nil || strconv.FormatUint(size, 10) != n {
		return artifactUnknown
	}
	if output.b.String() != receipt {
		return artifactChanged
	}
	return artifactAvailable
}
