package control

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

type archivedImage struct {
	ImageID, OS, Architecture, Variant string
	Tags                               []string
}
type uploadManifest struct {
	Checksum  string
	SizeBytes int64
	Images    []archivedImage
}

func supportsVariant(arch, wanted, host string) bool {
	if wanted == "" || wanted == host {
		return true
	}
	if arch == "arm64" && (wanted == "v8" || wanted == "v8.0") {
		return host == "" || host == "v8" || host == "v8.0"
	}
	return arch == "amd64" && wanted == "v1" && host == ""
}

func (q *request) importImages(ctx context.Context, c *client.Client, m imageAction, j *taskworker.Job, dir, server string, verify func(context.Context) error, evidence map[string]string) error {
	a := m.Archive
	if len(a.Images) == 0 || len(a.Images) > 1000 {
		return imageConflict("导入清单无效")
	}
	f, err := imagearchive.VerifiedUpload(ctx, dir, j.ID, j.LogKey, a.Checksum, a.SizeBytes)
	if err != nil {
		return imageConflict(imagearchive.FailureMessage(err))
	}
	defer os.Remove(f.Name())
	defer f.Close()
	v, err := c.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return err
	}
	hostVariant := ""
	if v.Arch == "arm" {
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil {
			return err
		}
		if match := regexp.MustCompile(`^armv([5-8])`).FindStringSubmatch(info.Info.Architecture); match != nil {
			hostVariant = "v" + match[1]
		}
	}
	check := func(before bool) (bool, error) {
		complete := true
		for _, im := range a.Images {
			if !dockerinventory.ImageID.MatchString(im.ImageID) || im.OS != v.Os || im.Architecture != v.Arch || !supportsVariant(v.Arch, im.Variant, hostVariant) {
				return false, imageConflict("归档平台与目标 Engine 不兼容")
			}
			for _, ref := range append([]string{im.ImageID}, im.Tags...) {
				got, err := inspectOptional(ctx, c, ref)
				if err != nil {
					return false, err
				}
				if before && ref != im.ImageID {
					if err = q.imageWritable(server, ref, got); err != nil {
						return false, err
					}
				}
				if got.ID == "" {
					complete = false
					continue
				}
				if got.ID != im.ImageID || got.Os != im.OS || got.Architecture != im.Architecture || !supportsVariant(got.Architecture, im.Variant, got.Variant) {
					return false, imageConflict("目标已有同名标签指向其他镜像或平台")
				}
			}
		}
		return complete, nil
	}
	ok, err := check(true)
	if err != nil {
		return err
	}
	if !ok {
		if err = verify(ctx); err != nil {
			return err
		}
		_, loadErr := (images.Engine{Client: c}).Load(ctx, f, nil)
		if rejectedImageStream(loadErr, "load") {
			return imageConflict("加载进度流返回 Engine 错误")
		}
		ok, err = check(false)
		if err != nil {
			return err
		}
		if !ok {
			if loadErr != nil {
				return uncertainImage("归档加载流中断或报错，未核实所有镜像与标签")
			}
			return imageConflict("加载后缺少预期镜像或标签")
		}
	}
	evidence["checksum"] = a.Checksum
	evidence["sizeBytes"] = fmt.Sprint(a.SizeBytes)
	ids := make([]string, len(a.Images))
	for i, im := range a.Images {
		ids[i] = im.ImageID
	}
	evidence["imageIds"] = strings.Join(ids, ",")
	return nil
}

var archiveFilename = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

func shellArgument(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func (m imageAction) exportDirectory(ctx context.Context, c *client.Client, ssh *transport.SSHClient, j *taskworker.Job, dir, id string, verify func(context.Context) error, evidence map[string]string) error {
	dest := m.Directory
	if m.Destination != "SERVER_DIRECTORY" || !validExportDir(dest) {
		return imageConflict("导出目录无效")
	}
	tmp, err := os.MkdirTemp(dir, ".engine-export-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	r, err := imagearchive.ExportDownload(ctx, c, tmp, j.ID, j.LogKey, id, m.Reference, m.ImageID, verify)
	if err != nil {
		return imageConflict(imagearchive.FailureMessage(err))
	}
	f, err := imagearchive.OpenDownload(tmp, j.ID, j.LogKey)
	if err != nil {
		return err
	}
	defer f.Close()
	name := m.archiveName()
	return publishImageArchive(ctx, ssh, dest, name, r, f, verify, evidence)
}

func publishImageArchive(ctx context.Context, ssh *transport.SSHClient, dest, name string, r imagearchive.Evidence, f *os.File, verify func(context.Context) error, evidence map[string]string) error {
	// Match the path normalization performed by the upload/preview API.
	dest = strings.TrimRight(dest, "/")
	if dest == "" {
		dest = "/"
	}
	session, err := ssh.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	stop := context.AfterFunc(ctx, func() { session.Close() })
	defer stop()
	const script = `umask 077
dir=$1
case "$dir" in "~") dir="$HOME";; "~/"*) dir="$HOME/${dir:2}";; esac
[[ "$(realpath -m -- "$dir")" == "$dir" ]]
mkdir -p -- "$dir"
cd -P -- "$dir"
[[ "$PWD" == "$dir" ]]
[[ ! -e "$2" && ! -L "$2" ]] || exit 73
tmp=$(mktemp -- .veyops-export-XXXXXXXX)
trap 'rm -f -- "$tmp"' EXIT
cat > "$tmp"
sum=$(sha256sum -- "$tmp")
[[ ${sum%% *} == "$3" ]]
ln -T -- "$tmp" "$2" || exit 73`
	if err = verify(ctx); err != nil {
		return err
	}
	session.Stdin = f
	err = session.Run("bash -eu -c " + shellArgument(script) + " -- " + shellArgument(dest) + " " + shellArgument(name) + " " + shellArgument(r.Checksum))
	if err != nil {
		if exit, ok := err.(interface{ ExitStatus() int }); ok && exit.ExitStatus() == 73 {
			return imageConflict("同名归档已存在，取消导出")
		}
		return uncertainImage("远端归档发布未确认，请核对目录与校验和")
	}
	evidence["filename"] = name
	evidence["checksum"] = r.Checksum
	evidence["configDigest"] = r.Config
	evidence["platform"] = r.Platform
	return nil
}

func validExportDir(dest string) bool {
	if len(dest) > 1024 || !(strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "~/")) {
		return false
	}
	parts := strings.Split(dest, "/")
	return !strings.ContainsRune(dest, '\\') &&
		strings.IndexFunc(dest, func(r rune) bool { return r < 32 || r == 127 }) < 0 &&
		!slices.Contains(parts, ".") && !slices.Contains(parts, "..")
}
func (m imageAction) archiveName() string {
	name := archiveFilename.ReplaceAllString(m.Reference, "-")
	if len(name) > 88 {
		name = name[:88]
	}
	if m.Reference == m.ImageID {
		name = "image"
	}
	name += "-" + m.ImageID[7:19] + ".tar.gz"

	return name
}
