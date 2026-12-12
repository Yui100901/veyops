package workspaceexec

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type containerJob struct {
	Socket, Name string
	Config       json.RawMessage
}

func local(ctx context.Context, job *containerJob, logs *output) (code int, err error) {
	var cfg container.Config
	var body struct{ HostConfig *container.HostConfig }
	if json.Unmarshal(job.Config, &cfg) != nil || json.Unmarshal(job.Config, &body) != nil || body.HostConfig == nil || cfg.Image == "" || cfg.Tty {
		return 0, errors.New("构建容器配置无效")
	}
	nonce := cfg.Labels["io.veyops.build"]
	if _, e := uuid.Parse(nonce); e != nil {
		return 0, errors.New("构建容器归属无效")
	}
	c, e := dockerendpoint.Open(job.Socket, nil)
	if e != nil {
		return 0, errors.New("构建容器端点无效")
	}
	defer c.Close()
	img, e := c.ImageInspect(ctx, cfg.Image)
	if errdefs.IsNotFound(e) {
		download, pullErr := c.ImagePull(ctx, cfg.Image, client.ImagePullOptions{})
		if pullErr != nil {
			return 0, errors.New("无法拉取构建容器镜像")
		}
		pullErr = download.Wait(ctx)
		download.Close()
		if pullErr != nil {
			return 0, errors.New("构建容器镜像拉取失败")
		}
		img, e = c.ImageInspect(ctx, cfg.Image)
	}
	if e != nil || !dockerinventory.ImageID.MatchString(img.ID) {
		return 0, errors.New("无法确认构建容器镜像")
	}
	cfg.Image = img.ID
	var id string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e := removeOwned(cleanup, c, job.Name, id, nonce); e != nil {
			err = errors.New("临时构建容器回收未确认，请核查 " + job.Name)
		}
	}()
	created, e := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: job.Name, Config: &cfg, HostConfig: body.HostConfig})
	if e != nil {
		return 0, errors.New("构建容器创建失败")
	}
	id = created.ID
	if _, e = c.ContainerStart(ctx, id, client.ContainerStartOptions{}); e != nil {
		return 0, errors.New("构建容器启动失败")
	}
	reader, e := c.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if e != nil {
		return 0, errors.New("无法获取构建容器日志")
	}
	defer reader.Close()
	if e = frames(reader, logs); e != nil {
		return 0, e
	}
	wait := c.ContainerWait(ctx, id, client.ContainerWaitOptions{})
	select {
	case <-ctx.Done():
		return 0, errors.New("构建容器执行已中断")
	case <-wait.Error:
		return 0, errors.New("无法确认构建容器退出状态")
	case status := <-wait.Result:
		if status.Error != nil || status.StatusCode < 0 {
			return 0, errors.New("构建容器退出状态无效")
		}
		return int(status.StatusCode), nil
	}
}
func removeOwned(ctx context.Context, c *client.Client, name, id, nonce string) error {
	if id == "" {
		existing, e := c.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if existing.Container.Config == nil || existing.Container.Config.Labels["io.veyops.build"] != nonce {
			return errors.New("归属不匹配")
		}
		id = existing.Container.ID
	}
	_, e := c.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if errdefs.IsNotFound(e) {
		return nil
	}
	return e
}
func frames(r io.Reader, logs *output) error {
	var header [8]byte
	for {
		if _, e := io.ReadFull(r, header[:]); e != nil {
			if e == io.EOF {
				return nil
			}
			return errors.New("构建日志帧不完整")
		}
		if header[0] != 1 && header[0] != 2 {
			return errors.New("构建日志来源无效")
		}
		n := int64(binary.BigEndian.Uint32(header[4:]))
		if n > 5<<20 {
			return errors.New("构建输出超过 5 MiB 限制")
		}
		source := "stdout"
		if header[0] == 2 {
			source = "stderr"
		}
		if _, e := io.CopyN(stream{logs, source}, r, n); e != nil {
			return errors.New("读取构建日志失败")
		}
	}
}
