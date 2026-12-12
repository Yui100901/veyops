package taskworker

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/imagebuild"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// Use the same tree receipt and confined extraction as workspace rebuilds.
// Exclude VCS metadata, staged inputs and markers from both the manifest and
// tar. The private staging directory is never reused after this invocation.
const graphBuildArchive = `
directory_entries() {
  find . -mindepth 1 \( -name .git -o -name .veyops -o -name '.veyops-owner-*' \) -prune -o "$@"
}
if [[ "$directory" != . ]]; then work="$work/$directory"; fi
[[ -d "$work" && ! -L "$work" && "$(realpath -e -- "$work")" == "$work" ]]
cd -P -- "$work"
measured=$(artifact_digest DIRECTORY "$work" yes)
printf '%s\n' "$measured"
directory_entries -print0 | tar --hard-dereference --null --no-recursion -czf - -T -
`

func graphBuildSource(ctx context.Context, archive *os.File, dest string) error {
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	buf := bufio.NewReaderSize(archive, 128)
	line, err := buf.ReadSlice('\n')
	if err != nil {
		return err
	}
	digest, size, ok := strings.Cut(string(line[:len(line)-1]), ":")
	n, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || n < 0 || n > imagebuild.MaxContext || !graphChecksum.MatchString(digest) {
		return errGraphPath
	}
	return workspace.Restore(ctx, buf, dest, workspace.Digest{}, workspace.Digest{SHA256: digest, SizeBytes: n}, true)
}

func (h *Host) graphImageBuild(ctx context.Context, j *Job, t Target, w *canvasSession, first bool) Result {
	g := j.graph
	b := g.Build
	if h.vault == nil || b == nil || !b.Valid() {
		return failed("", "镜像构建绑定无效")
	}
	dir, err := os.MkdirTemp("", "veyops-graph-image-")
	if err != nil {
		return failed("", "无法准备镜像构建目录")
	}
	defer os.RemoveAll(dir)
	file, err := os.OpenFile(filepath.Join(dir, "context.tar"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return failed("", "无法准备镜像构建归档")
	}
	defer file.Close()
	script := graphFileScript(w, first)
	fmt.Fprintf(script, "directory=%s\n", canvasQuote(b.ContextPath))
	script.WriteString(graphBuildArchive)
	var received int
	result := sshRun(ctx, h.queue, h.vault, t, "bash -s", []byte(script.String()), func(chunk []byte) error {
		if len(chunk) > imagebuild.MaxContext-received {
			return overBudget
		}
		received += len(chunk)
		_, err := file.Write(chunk)
		return err
	}, func(ctx context.Context) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return g.checkDocker(ctx, tx, j, t) })
	}, nil)
	if result.Status != "SUCCESS" {
		return result
	}
	source := filepath.Join(dir, "source")
	if graphBuildSource(ctx, file, source) != nil || file.Truncate(0) != nil {
		return failed("", "构建目录内容、大小或路径校验失败")
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return failed("", "构建归档不可用")
	}
	receipt, err := imagebuild.Prepare(ctx, source, b.Dockerfile, file)
	if err != nil {
		return failed("", "无法生成构建上下文，请检查 Dockerfile、忽略规则和归档内容")
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return failed("", "构建归档不可用")
	}
	r := GraphBuildReceipt{BuildInputs: GraphBuildInputs{GraphBuild: *b, Digest: receipt.Source, BuildArgs: []string{}}}
	dispatched := false
	err = h.withGraphDocker(ctx, j, t, func(ctx context.Context, c *client.Client, guard func() error) error {
		ref := b.reference(g.RunID)
		engine, err := graphEngineID(ctx, c)
		if err != nil {
			return err
		}
		if _, err := c.ImageInspect(ctx, ref); !errdefs.IsNotFound(err) {
			return errGraphPath
		}
		if err := guard(); err != nil {
			return err
		}
		dispatched = true
		id, err := imagebuild.Build(ctx, c, file, imagebuild.Options{EngineID: engine, Reference: ref, Dockerfile: b.Dockerfile})
		if err != nil {
			return err
		}
		r.ImageID, r.Platform, err = graphImageInfo(ctx, c, ref)
		if err != nil || id != r.ImageID {
			return errGraphPath
		}
		r.EngineID, err = graphEngineID(ctx, c)
		if err != nil || engine != r.EngineID || !r.Valid(*b) {
			return errGraphPath
		}
		return nil
	})
	if err != nil {
		if dispatched {
			return uncertain("构建未返回可核验的镜像身份，请核查目标机")
		}
		return failed("", "Docker 引擎、权限或本次构建标签不可用")
	}
	raw, _ := json.Marshal(r)
	if err = h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := g.checkDocker(ctx, tx, j, t); err != nil {
			return err
		}
		return one(tx.ExecContext(ctx, `update execution_node_runs set output_json=$1 where run_id=$2 and id=$3 and task_id=$4
		and status='RUNNING' and output_json is null and node_type='BUILD'`, string(raw), g.RunID, g.NodeRowID, j.ID))
	}); err != nil {
		return uncertain("镜像已构建，构建回执未获确认，请核查目标机")
	}
	return success()
}
