package targetgit

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/transport"
)

// Resolve uses an already authenticated, context-bound SSH connection. An
// event can only select a commit advertised by this host for the approved ref.
func Resolve(c *transport.SSHClient, url, user, password, mode, selected string) (Receipt, error) {
	return ResolveWithIdentity(c, url, user, password, mode, selected, nil)
}

func ResolveWithIdentity(c *transport.SSHClient, url, user, password, mode, selected string, id *gitssh.Identity) (Receipt, error) {
	p := input{Action: "resolve", URL: url, Username: user, Password: password, Mode: mode, Selected: selected, sshURL: id != nil, identity: id}
	if err := p.validate(); err != nil {
		return Receipt{}, err
	}
	var out bytes.Buffer
	if err := p.execute(c, &out); err != nil {
		return Receipt{}, err
	}
	var v Receipt
	err := json.Unmarshal(out.Bytes(), &v)
	return v, err
}

func validDirectory(directory string) bool {
	return strings.TrimSpace(directory) != "" && directory != "." && directory != ".." &&
		!strings.ContainsAny(directory, "/\\") && !strings.ContainsFunc(directory, unicode.IsControl) &&
		!strings.EqualFold(directory, ".git") && !strings.HasPrefix(strings.ToLower(directory), ".veyops")
}

// CheckoutCommand runs from an authenticated workspace, before exporting
// user-provided variables. Credentials travel exclusively on stdin. The
// detached tree becomes visible only after the entire fetch has succeeded.
func CheckoutCommand(url, commit, directory string, full bool) (string, error) {
	if !validDirectory(directory) {
		return "", errors.New("无效的仓库检出目录")
	}
	p := input{Action: "resolve", Mode: "COMMIT", URL: url, Selected: commit, Full: full, sshURL: gitssh.Valid(url)}
	if err := p.validate(); err != nil {
		return "", err
	}
	p.Action = "checkout"
	args := p.arguments()
	args[len(args)-3] = `"$stage"`
	return `set -eu
umask 077
dest=` + quote("./"+directory) + `
test ! -e "$dest" && test ! -L "$dest" || exit 125
stage=$(mktemp -d "$PWD/.veyops-checkout-XXXXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
` + strings.Join(args, " ") + `
mv -nT -- "$stage/repo" "$dest"
test ! -d "$stage/repo"
`, nil
}
