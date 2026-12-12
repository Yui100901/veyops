// Package release switches a prepared version on an authenticated SFTP channel.
package release

import (
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

func activationRoot(client *sftp.Client, root string) (string, error) {
	if strings.HasPrefix(root, "~/") {
		home, err := client.RealPath(".")
		if err != nil {
			return "", err
		}
		root = strings.TrimSuffix(home, "/") + "/" + strings.TrimPrefix(root, "~/")
	}
	if !path.IsAbs(root) || root == "/" || root != path.Clean(root) {
		return "", Problem("发布根目录无效")
	}
	real, err := client.RealPath(root)
	if err != nil || real != root {
		return "", Problem("发布根目录已变化")
	}
	return root, nil
}

// Problem describes a validation failure that is safe to include in a task log.
type Problem string

func (p Problem) Error() string { return string(p) }

// Observe reads a stable current link and verifies its owner and release directory.
func Observe(client *sftp.Client, root, owner string) (string, error) {
	root, err := activationRoot(client, root)
	if err != nil {
		return "", err
	}
	current := path.Join(root, "current")
	link, err := client.ReadLink(current)
	version, ok := strings.CutPrefix(link, "releases/")
	if err != nil || !ok || len(version) != 36 || uuid.Validate(version) != nil {
		return "", Problem("当前发布链接不可核对")
	}
	if err := Check(client, root, owner, version, &version); err != nil {
		return "", err
	}
	observed, err := client.ReadLink(current)
	if err != nil || observed != link {
		return "", Problem("观测期间发布链接已变化")
	}
	return version, nil
}

func Check(client *sftp.Client, root, owner, version string, expected *string) error {
	return activate(client, root, owner, version, expected, false)
}

// The caller holds the per-host deployment lock and has already authorized the
// frozen artifact and target. Read back current before reporting activation.
func Activate(client *sftp.Client, root, owner, version string, expected *string) error {
	return activate(client, root, owner, version, expected, true)
}

func activate(client *sftp.Client, root, owner, version string, expected *string, apply bool) error {
	if len(version) != 36 || uuid.Validate(version) != nil {
		return Problem("发布版本标识无效")
	}
	ids := strings.Split(owner, ":")
	if len(ids) != 3 {
		return Problem("发布归属无效")
	}
	for _, id := range ids {
		if len(id) != 36 || uuid.Validate(id) != nil {
			return Problem("发布归属无效")
		}
	}
	root, err := activationRoot(client, root)
	if err != nil {
		return err
	}
	marker := path.Join(root, ".veyops-managed")
	info, err := client.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return Problem("缺少发布目录归属记录")
	}
	f, err := client.Open(marker)
	if err != nil {
		return err
	}
	identity, err := io.ReadAll(io.LimitReader(f, int64(len(owner)+1)))
	f.Close()
	if err != nil || string(identity) != owner {
		return Problem("发布目录归属已变化")
	}
	link := "releases/" + version
	for _, rel := range []string{"releases", link} {
		dir, err := client.Lstat(path.Join(root, rel))
		if err != nil || !dir.IsDir() {
			return Problem("候选发布目录不可用")
		}
	}
	current := path.Join(root, "current")
	info, err = client.Lstat(current)
	if err == nil {
		if info.Mode()&fs.ModeSymlink == 0 {
			return Problem("当前发布位置不是版本链接")
		}
		previous, err := client.ReadLink(current)
		if err != nil {
			return err
		}
		if previous == link {
			return nil
		}
		id, ok := strings.CutPrefix(previous, "releases/")
		if !ok || len(id) != 36 || uuid.Validate(id) != nil {
			return Problem("当前发布链接指向未知位置")
		}
		if expected != nil && *expected != id {
			return Problem("当前版本与确认的版本不一致")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	} else if expected != nil && *expected != "" {
		return Problem("确认的当前版本已缺失")
	}
	if _, ok := client.HasExtension("posix-rename@openssh.com"); !ok {
		return Problem("目标 SFTP 不支持原子替换发布链接")
	}
	if !apply {
		return nil
	}
	staged := path.Join(root, ".current-"+uuid.NewString())
	if err := client.Symlink(link, staged); err != nil {
		return err
	}
	defer client.Remove(staged)
	if err := client.PosixRename(staged, current); err != nil {
		return Problem("切换发布链接失败")
	}
	observed, err := client.ReadLink(current)
	if err != nil || observed != link {
		return Problem("发布链接切换结果尚未确认")
	}
	return nil
}
