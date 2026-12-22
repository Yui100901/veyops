package targetgit

import (
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/gitcheckout"
)

// Materialize only the reviewed gitlink. Do not invoke submodule update,
// run .gitmodules commands, resolve branch tips, or inherit parent auth.
func SubmoduleCommand(parent, parentSHA, path, url, commit string, full bool) (string, error) {
	if !gitcheckout.ValidPath(path) || !sha.MatchString(parentSHA) || !validDirectory(parent) {
		return "", errors.New("子模块检出位置无效")
	}
	parts := strings.Split(path, "/")
	child, err := CheckoutCommand(url, commit, parts[len(parts)-1], full)
	if err != nil {
		return "", err
	}
	var cmd strings.Builder
	cmd.WriteString(`set -eu
unset CDPATH GIT_DIR GIT_WORK_TREE
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
`)
	enter := func(dir string) {
		cmd.WriteString("test ! -L " + quote("./"+dir) + "\ncd -P -- " + quote("./"+dir) + "\n")
	}
	enter(parent)
	cmd.WriteString(`test "$(git rev-parse HEAD </dev/null)" = ` + quote(parentSHA) + `
test "$(git --literal-pathspecs ls-tree HEAD -- ` + quote(path) + ` </dev/null | cut -f1)" = ` + quote("160000 commit "+commit) + "\n")
	for _, dir := range parts[:len(parts)-1] {
		enter(dir)
	}
	cmd.WriteString("rmdir -- " + quote("./"+parts[len(parts)-1]) + "\n")
	cmd.WriteString(child)
	return cmd.String(), nil
}
