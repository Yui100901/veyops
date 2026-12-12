package taskworker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/workspace"
)

// GraphRelayPin binds a source reader without persisting the credential or
// exposing an SSH endpoint in the preview. Unattended reads require the same
// credential-revision grant as unattended writes.
func GraphRelayPin(ctx context.Context, tx *sql.Tx, server string, automatic bool) (Target, string, error) {
	var t Target
	err := tx.QueryRowContext(ctx, `select s.id,s.host,s.port,s.username,s.host_key_fingerprint,c.id,c.nonce
 from servers s join credentials c on c.id=s.credential_id where s.id=$1 and s.is_active=1
 and c.type in ('SSH_PASSWORD','SSH_KEY') and c.status='ACTIVE'
 and ($2=false or c.nonce=s.automatic_execution_credential_nonce)`, server, automatic).Scan(
		&t.ID, &t.Host, &t.Port, &t.Username, &t.HostKeyFingerprint, &t.CredentialID, &t.CredentialNonce)
	if err != nil || t.HostKeyFingerprint == "" || t.CredentialNonce == "" {
		return t, "", errGraphPath
	}
	b, _ := json.Marshal(t)
	return t, fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

type graphRelay struct {
	source   Target
	instance string
	physical GraphPhysical
	history  bool
}

func (p GraphPhysical) links() string {
	if p.Kind == "DIRECTORY" && p.Collection == "WORK_DIRECTORY" && p.RelativePath == "." && p.SnapshotMode == "FULL" && validPathID(p.SnapshotRun) {
		return "yes"
	}
	return "no"
}

func (p GraphPhysical) relay(ctx context.Context, tx *sql.Tx, id, pin string, history, automatic bool) (graphRelay, error) {
	var r graphRelay
	src, current, err := GraphRelayPin(ctx, tx, p.ServerID, automatic)
	if err != nil || pin != current || p.HostKey != src.HostKeyFingerprint || p.Bytes > workspace.MaxRestore {
		return r, errGraphPath
	}
	return graphRelay{src, id, p, history}, nil
}

//go:embed graph_slot.sh
var graphSlotScript string

//go:embed graph_receive.sh
var graphReceiveScript string

func (h *Host) transferGraphPath(ctx context.Context, r graphRelay, target Target, w *canvasSession, check func(context.Context) error) Result {
	if r.source.ID == target.ID {
		return failed("", "产物来源无效")
	}
	scratch, err := os.MkdirTemp("", "veyops-transfer-")
	if err != nil {
		return failed("", "无法创建转运临时目录")
	}
	defer os.RemoveAll(scratch)
	wire, err := os.CreateTemp(scratch, "payload-")
	if err != nil {
		return failed("", "无法创建转运缓存")
	}
	defer wire.Close()

	// The job already occupies the destination endpoint. Never wait on a
	// second permit while holding the first one, including reciprocal relays.
	address := func(t Target) string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }
	release := func() {}
	if address(r.source) != address(target) {
		var ok bool
		release, ok = h.Connections.TryAcquire(address(r.source), true)
		if !ok {
			return failed("", "来源服务器的转运通道繁忙，请稍后重试")
		}
	}
	got := r.download(ctx, h, wire, check)
	release()
	if got.Status != "SUCCESS" {
		return got
	}
	if r.normalize(ctx, wire, scratch, w.marker) != nil {
		return failed("", "产物内容、路径或校验信息与登记版本不一致")
	}
	p := r.physical
	script := graphFileScript(w, false)
	fmt.Fprintf(script, "instance=%s\nkind=%s\nreceipt=%s:%d\nlinks=%s\nhistory=%t\n", r.instance, p.Kind, p.Digest, p.Bytes, p.links(), r.history)
	script.WriteString(strings.ReplaceAll(graphReceiveScript, "\r\n", "\n"))
	script.WriteByte(0)
	// Frame the trusted script on the private channel. The remaining bytes
	// are data read by tar or cat and can never be parsed as shell commands.
	input := io.MultiReader(strings.NewReader(script.String()), wire)
	return sshInput(ctx, h.queue, h.vault, target, `bash -c 'IFS= read -r -d "" script || exit 125; source /dev/fd/3 3<<<"$script"'`, input, func([]byte) error { return errGraphPath }, check, nil, nil)
}

func (r graphRelay) download(ctx context.Context, h *Host, wire *os.File, check func(context.Context) error) Result {
	p := r.physical
	var b bytes.Buffer
	b.WriteString("set -euo pipefail\nunset CDPATH\n")
	b.WriteString(workspace.RemoteDigest())
	b.WriteString(strings.ReplaceAll(graphSlotScript, "\r\n", "\n"))
	fmt.Fprintf(&b, `
slot="$(realpath -e -- "$HOME")/.veyops/artifacts/%s"
kind=%s
owner=%s
links=%s
[[ "$slot/payload" == %s ]]
check_slot
[[ "$measured" == %s:%d ]]
if [[ "$kind" == FILE ]]; then
  cat -- "$slot/payload"
else
  tar --hard-dereference -czf - -C "$slot/payload" .
fi
`, r.instance, p.Kind, p.Token, p.links(), canvasQuote(p.Path), p.Digest, p.Bytes)
	remaining := int64(workspace.MaxRestore)
	if p.Kind == "FILE" {
		remaining = p.Bytes
	}
	return sshRun(ctx, h.queue, h.vault, r.source, "bash -s", b.Bytes(), func(chunk []byte) error {
		remaining -= int64(len(chunk))
		if remaining < 0 {
			return overBudget
		}
		_, err := wire.Write(chunk)
		return err
	}, check, nil)
}

// Never forward a producer-controlled tar stream to another server. Restore
// below a private root, verify the complete v1 manifest and generate a new
// archive from the verified tree. No source owner files are transported.
func (r graphRelay) normalize(ctx context.Context, wire *os.File, scratch, marker string) error {
	if _, err := wire.Seek(0, io.SeekStart); err != nil {
		return err
	}
	p := r.physical
	want := workspace.Digest{SHA256: p.Digest, SizeBytes: p.Bytes}
	if p.Kind == "FILE" {
		actual, err := workspace.File(ctx, wire)
		if err != nil || actual != want || r.history {
			return errGraphPath
		}
	} else {
		dir := filepath.Join(scratch, "restored")
		if err := workspace.Restore(ctx, wire, dir, workspace.Digest{}, want, p.links() == "yes"); err != nil {
			return err
		}
		if r.history {
			for _, reserved := range []string{".veyops", marker} {
				if _, err := os.Lstat(filepath.Join(dir, reserved)); !os.IsNotExist(err) {
					return errGraphPath
				}
			}
		}
		if err := wire.Truncate(0); err != nil {
			return err
		}
		if _, err := wire.Seek(0, io.SeekStart); err != nil {
			return err
		}
		compressed := gzip.NewWriter(wire)
		tarball := tar.NewWriter(compressed)
		if err := errors.Join(tarball.AddFS(os.DirFS(dir)), tarball.Close(), compressed.Close(), ctx.Err()); err != nil {
			return err
		}
	}
	_, err := wire.Seek(0, io.SeekStart)
	return err
}
