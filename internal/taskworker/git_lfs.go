package taskworker

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

//go:embed git_lfs.py
var lfsHelper string

// SSH receives only the validated pointers and bytes. Basic credentials and
// short-lived download actions never reach the execution host or task logs.
func (h *Host) materializeLFS(ctx context.Context, project string, t Target, w *canvasSession, c GraphCheckout, emit func([]byte) error, check func(context.Context) error) Result {
	manifest := c.Source.LFS
	remote, err := h.checkoutCredentials(ctx, project, t.ID, c)
	if err != nil || !manifest.Valid() || !remote.SupportsLFS() {
		return failed("", "Git LFS 仓库授权已失效")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	guard := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		if _, err := h.queue.credential(ctx, t, h.vault); err != nil {
			return ErrLease
		}
		if _, err := h.checkoutCredentials(ctx, project, t.ID, c); err != nil {
			return ErrLease
		}
		return nil
	}
	input, writer := io.Pipe()
	completed := make(chan error, 1)
	go func() {
		// The first write waits until the pinned SSH session is ready.
		err := json.NewEncoder(writer).Encode(map[string]any{"directory": c.Directory, "files": manifest.Files})
		if err == nil {
			err = remote.DownloadLFS(ctx, manifest, func() error { return guard(ctx) }, writer)
		}
		if err == nil {
			_, err = writer.Write([]byte{0})
		}
		writer.Close()
		completed <- err
	}()
	plain := *w
	plain.exports = ""
	script := plain.script(Step{Command: "python3 -I -S -c " + canvasQuote(lfsHelper)}, false, false, true)
	var receipt bytes.Buffer
	r := sshInput(ctx, h.queue, h.vault, t, script, input, func(p []byte) error {
		if receipt.Len()+len(p) > 128 {
			return overBudget
		}
		_, e := receipt.Write(p)
		return e
	}, guard, nil, nil)
	input.Close()
	cancel()
	downloadErr := <-completed
	if r.Status != "SUCCESS" {
		if r.Status == "FAILED" {
			switch {
			case errors.Is(downloadErr, gitmetadata.ErrLFSRoute):
				r.Message = gitmetadata.ErrLFSRoute.Error()
			case errors.Is(downloadErr, gitmetadata.ErrLFSObject):
				r.Message = gitmetadata.ErrLFSObject.Error()
			case errors.Is(downloadErr, ErrLease):
				r.Message = "LFS 下载授权已变化"
			default:
				r.Message = "LFS 未完成，请核对执行机工具、指针和文件完整性。" + r.Message
			}
		}
		return r
	}
	if downloadErr != nil || receipt.String() != fmt.Sprintf("LFS %d %d\n", len(manifest.Files), manifest.Bytes()) {
		return uncertain("Git LFS 回执不完整，请核查工作区")
	}
	if emit([]byte(fmt.Sprintf("Git LFS 已完整校验 %d 个文件，共 %d 字节\n", len(manifest.Files), manifest.Bytes()))) != nil {
		return uncertain("LFS 校验完成但日志写入失败")
	}
	return r
}
