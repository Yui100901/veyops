package control

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/imagebuild"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/Yui100901/veyops/internal/workspace"
)

type rebuildContext struct {
	dir     string
	file    *os.File
	receipt imagebuild.ContextReceipt
}

func (c *rebuildContext) close() {
	if c.file != nil {
		c.file.Close()
	}
	if c.dir != "" {
		_ = os.RemoveAll(c.dir)
	}
}

func (p *rebuildPlan) prepare(q *request, e rebuildEnvironment) (*rebuildContext, error) {
	c := &rebuildContext{}
	dir, err := os.MkdirTemp("", "veyops-rebuild-")
	if err != nil {
		return nil, err
	}
	c.dir = dir
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()
	source := filepath.Join(dir, "source")
	if p.Mode == "WORKSPACE" {
		if err = restoreRebuildSource(q, e.workspace, source); err != nil {
			return nil, err
		}
	} else {
		for i, repo := range e.repos {
			ref := &p.Recipe.Sources[i]
			user, pass, err := q.checkoutAuth(repo)
			if err != nil {
				return nil, err
			}
			remote := gitmetadata.Repository{URL: field(repo, "clone_url"), User: user, Password: pass}
			dest := filepath.Join(source, ref.Path)
			if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				return nil, err
			}
			checked, err := remote.Checkout(q.Context(), dest, ref.CommitSHA, false)
			if err != nil || checked.CommitSHA != ref.CommitSHA {
				return nil, reject(409, "无法检出预览指定的 Git 提交")
			}
			if ref.Subject == "" {
				ref.Subject = checked.Subject
			}
		}
	}
	base, err := archivefile.Directory(source, strings.Split(p.Recipe.ContextPath, "/")...)
	if err != nil {
		return nil, reject(409, "构建目录不存在或越界")
	}
	defer base.Close()
	c.file, err = os.OpenFile(filepath.Join(dir, "context.tar"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	c.receipt, err = imagebuild.Prepare(q.Context(), base.Name(), p.Recipe.Dockerfile, c.file)
	if err != nil {
		return nil, reject(409, "无法生成构建上下文，请检查 Dockerfile、忽略规则和归档内容")
	}
	if _, err = c.file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	ok = true
	return c, nil
}

// Read the snapshot through the verified owner and workspace lock. No copy, checkout
// or build ever writes inside the retained source, even for a same-server rebuild.
const streamWorkspace = `
if [[ "$mode" == workspace ]]; then
 cd -- "$workspace"
 workspace_entries -print0 | tar --hard-dereference --null --no-recursion -czf - -T - >&3
else
 cd -- "$slot/payload"
 tar --hard-dereference -czf - . >&3
fi
`

func restoreRebuildSource(q *request, e artifactEvidence, dest string) error {
	r, p := e.Row, e.Physical
	tree := workspace.Digest{SHA256: field(p, "sha256"), SizeBytes: int64(p["sizeBytes"].(float64))}
	bad := reject(409, "工作区不可用或内容校验失败，请重新选择")
	if r["storage_type"] == "LOCAL_FILE" {
		key := storedArchiveName(field(r, "storage_type"), field(r, "storage_key"), field(r, "archive_key"))
		size, _ := r["size_bytes"].(int64)
		archive := workspace.Digest{SHA256: field(r, "checksum"), SizeBytes: size}
		if key == "" || size <= 0 || !artifactDigest.MatchString(archive.SHA256) {
			return bad
		}
		root, err := archivefile.Directory(taskLogDir(), "artifacts")
		if err != nil {
			return bad
		}
		defer root.Close()
		src, err := archivefile.Open(root, key)
		if err != nil {
			return bad
		}
		defer src.Close()
		if workspace.Restore(q.Context(), src, dest, archive, tree, false) != nil {
			return bad
		}
		return nil
	}
	script, err := q.artifactScript(e)
	if err != nil {
		return bad
	}
	t := e.Host
	release, err := q.api.Connections.Acquire(q.Context(), net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return err
	}
	defer release()
	err = q.withDockerSSH(q.Context(), t, func(conn *transport.SSHClient) error {
		session, err := conn.NewSession()
		if err != nil {
			return err
		}
		defer session.Close()
		session.Stdin = strings.NewReader("exec 3>&1\nexec 1>&2\n" + script + streamWorkspace)
		stdout, err := session.StdoutPipe()
		if err != nil {
			return err
		}
		if err = session.Start("bash -s"); err != nil {
			return err
		}
		if err = workspace.Restore(q.Context(), stdout, dest, workspace.Digest{}, tree, p["snapshotMode"] == "FULL"); err != nil {
			return err
		}
		return session.Wait()
	})
	if err != nil {
		return bad
	}
	return nil
}
