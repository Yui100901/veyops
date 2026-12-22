package control

import (
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/gitcheckout"
	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/transport"
)

func (q *request) pinGraphLFS(client *transport.SSHClient, flow, src object, probe func(object) (gitmetadata.Repository, error)) error {
	s, err := client.NewSession()
	if err != nil {
		return graphGitIssue(flow, "执行机无法启动 LFS 预检")
	}
	defer s.Close()
	if s.Run(`python3 -I -S -c 'import hashlib, json, os, sys; sys.exit(0 if sys.platform.startswith("linux") and sys.version_info >= (3, 8) and os.open in os.supports_dir_fd and hasattr(os, "O_NOFOLLOW") else 1)'`) != nil {
		return graphGitIssue(flow, "Git LFS 需要 Linux 执行机和 Python 3.8 以上版本")
	}
	r, err := probe(src)
	if err != nil {
		return err
	}
	m, err := r.LFSPointers(q.Context(), field(src, "commitSha"))
	if err != nil {
		if errors.Is(err, gitmetadata.ErrLFSPointer) || errors.Is(err, gitmetadata.ErrLFSRoute) {
			return graphGitIssue(flow, err.Error())
		}
		return graphGitIssue(flow, "管理端无法读取固定提交中的 LFS 指针，请核对仓库授权和元数据大小")
	}
	r, err = probe(src)
	if err != nil {
		return err
	}
	if err = r.CheckLFS(q.Context(), m); err != nil {
		return graphGitIssue(flow, err.Error())
	}
	src["lfs"] = m
	return nil
}

func publicLFS(raw any) object {
	if raw == nil {
		return nil
	}
	var m gitcheckout.LFS
	if json.Unmarshal([]byte(encode(raw)), &m) != nil || !m.Valid() {
		return nil
	}
	return object{"files": len(m.Files), "bytes": m.Bytes()}
}
