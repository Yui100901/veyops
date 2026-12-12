package taskworker

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// CanvasWorkspace is a frozen target workspace. Only plain variables are
// accepted by the submitter. SSH credentials are never included here.
type CanvasWorkspace struct {
	ServiceID string            `json:"serviceId,omitempty"`
	Root      string            `json:"root"`
	Slug      string            `json:"slug"`
	Retention string            `json:"retention"`
	Variables map[string]string `json:"variables"`
}

type canvasSession struct {
	parent, id, marker, exports, retention string
}

var canvasSlug = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")
var canvasKey = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,127}$")
var invalidWorkspace = errors.New("运维画布的目录、变量或命令长度无效")

func canvasQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// Validate is also run during preview, before a worker can claim a target.
func (w CanvasWorkspace) Validate(steps []Step) error {
	_, err := w.session(uuid.Nil.String(), steps)
	return err
}

func (w CanvasWorkspace) session(id string, steps []Step) (*canvasSession, error) {
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id || !canvasSlug.MatchString(w.Slug) || !slices.Contains([]string{"ALWAYS_CLEAN", "KEEP_ON_FAILURE", "ALWAYS_KEEP"}, w.Retention) {
		return nil, invalidWorkspace
	}
	root := strings.TrimPrefix(w.Root, "~")
	if !strings.HasPrefix(root, "/") || root == "/" || path.Clean(root) != root || strings.ContainsFunc(root, unicode.IsControl) {
		return nil, invalidWorkspace
	}
	parent := canvasQuote(root + "/" + w.Slug)
	if root != w.Root {
		parent = "\"$HOME\"" + parent
	}
	var exports strings.Builder
	for _, key := range slices.Sorted(maps.Keys(w.Variables)) {
		v := w.Variables[key]
		if !canvasKey.MatchString(key) || strings.ContainsRune(v, 0) || key == "VEYOPS_RUN_ID" || key == "VEYOPS_WORKSPACE" {
			return nil, invalidWorkspace
		}
		fmt.Fprintf(&exports, "export %s=%s || exit 125\n", key, canvasQuote(v))
	}
	for _, s := range steps {
		if strings.HasPrefix(s.Directory, "/") || strings.ContainsFunc(s.Directory, unicode.IsControl) || slices.Contains(strings.Split(s.Directory, "/"), "..") ||
			strings.ContainsRune(s.Command, 0) || exports.Len()+len(canvasQuote(s.Command))+len(canvasQuote(s.Directory))+len(parent) > 120*1024 {
			return nil, invalidWorkspace
		}
	}
	return &canvasSession{parent: parent, id: id, marker: ".veyops-owner-" + uuid.NewString(), exports: exports.String(), retention: w.Retention}, nil
}

// Use a target row UUID, not the parent task ID. Two registrations may point
// at one machine. Never adopt or clean a directory left by another attempt.
// Run the reviewed command in a child shell so exit, cd and exported variables
// cannot redirect the parent's cleanup or change the next step's directory.
func (w *canvasSession) script(step Step, first, last, previousOK bool) string {
	var b strings.Builder
	b.WriteString("unset CDPATH\n")
	if first {
		fmt.Fprintf(&b, "(umask 077; mkdir -p -- %s) || exit 125\n", w.parent)
	}
	fmt.Fprintf(&b, "cd -P %s || exit 125\n", w.parent)
	if first {
		fmt.Fprintf(&b, "(umask 077; mkdir -- %s && : > %s/%s) || exit 125\n", w.id, w.id, w.marker)
	}
	fmt.Fprintf(&b, "[ ! -L %s ] && [ -f %s/%s ] || exit 125\n(\ncd -P %s || exit 125\n", w.id, w.id, w.marker, w.id)
	fmt.Fprintf(&b, "export VEYOPS_RUN_ID=%s VEYOPS_WORKSPACE=\"$PWD\"\n", w.id)
	if step.Directory != "" && step.Directory != "." {
		fmt.Fprintf(&b, "cd -P %s || exit 125\ncase \"$PWD/\" in \"$VEYOPS_WORKSPACE/\"*) ;; *) exit 125 ;; esac\n", canvasQuote("./"+step.Directory))
	}
	b.WriteString(w.exports)
	b.WriteString("exec /bin/sh -c " + canvasQuote(step.Command) + "\n)\nstatus=$?\n")
	clean := ""
	if w.retention == "ALWAYS_CLEAN" {
		if last {
			clean = "true"
		} else if step.FailurePolicy != "CONTINUE" {
			clean = "[ \"$status\" -ne 0 ]"
		}
	} else if w.retention == "KEEP_ON_FAILURE" && last && previousOK {
		clean = "[ \"$status\" -eq 0 ]"
	}
	if clean != "" {
		fmt.Fprintf(&b, "if %s; then\n[ ! -L %s ] && [ -f %s/%s ] && rm -rf -- %s || exit 125\nfi\n", clean, w.id, w.id, w.marker, w.id)
	}
	b.WriteString("exit \"$status\"\n")
	return b.String()
}
