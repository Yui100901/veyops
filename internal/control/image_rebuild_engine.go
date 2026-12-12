package control

import (
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/moby/moby/client"
)

func rebuildSocket(isolated bool) (string, error) {
	socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	if isolated {
		socket = os.Getenv("WEBHOOK_BUILD_DOCKER_SOCKET")
	} else if dc := os.Getenv("DOCKER_CONTEXT"); dc != "" && dc != "default" {
		socket = ""
	}
	if !strings.HasPrefix(socket, "/") {
		return "", reject(409, "原构建引擎不可用，请检查管理端 Docker 配置")
	}
	return socket, nil
}

func (e rebuildEnvironment) engine(q *request, preview bool, f func(*client.Client) error) error {
	open := func(dial dockerendpoint.Dial) error {
		timeout := 21 * time.Minute
		if preview {
			timeout = 30 * time.Second
		}
		c, err := dockerendpoint.OpenTimeout(e.socket, dial, timeout)
		if err != nil {
			return reject(502, "Docker 引擎连接不可用")
		}
		defer c.Close()
		return f(c)
	}
	if e.host.ID == "" {
		return open(nil)
	}
	return q.withDockerSocket(q.Context(), e.host, open)
}

func (p *rebuildPlan) inspect(q *request, c *client.Client, e rebuildEnvironment, preview bool) error {
	ctx := q.Context()
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.ID == "" {
		return reject(502, "无法获取 Docker 引擎身份")
	}
	if p.EngineID != "" && info.Info.ID != p.EngineID {
		return reject(409, "Docker 引擎已变化")
	}
	p.EngineID = info.Info.ID
	v, err := c.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil || v.Os == "" || v.Arch == "" {
		return reject(502, "无法获取构建平台")
	}
	variant := ""
	if v.Arch == "arm" {
		if m := regexp.MustCompile(`^armv([5-8])`).FindStringSubmatch(info.Info.Architecture); m != nil {
			variant = "v" + m[1]
		}
	}
	if p.ArtifactID == "" {
		im, err := c.ImageInspect(ctx, p.OldImageID)
		if err != nil || im.ID != p.OldImageID {
			return reject(409, "所选服务器镜像已不可用")
		}
		external := strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/")
		if p.Platform != "" && !preview && p.Platform != strings.TrimSuffix(v.Os+"/"+v.Arch+"/"+variant, "/") {
			return reject(409, "预览后的引擎架构发生变化")
		}
		p.Platform = external
	}
	if p.Platform != "" {
		parts := strings.Split(p.Platform, "/")
		if len(parts) < 2 || len(parts) > 3 || parts[0] != v.Os || parts[1] != v.Arch || len(parts) == 3 && !supportsVariant(v.Arch, parts[2], variant) {
			return reject(409, "历史镜像平台与当前构建平台不符")
		}
	}
	p.Platform = strings.TrimSuffix(v.Os+"/"+v.Arch+"/"+variant, "/")
	im, err := inspectOptional(ctx, c, p.Reference)
	if err != nil || im.ID != "" {
		return reject(409, "重建标签已存在或无法核对，请重新预览")
	}
	if preview && e.registry["credential_id"] != nil {
		user, pass, err := q.registryLogin(e.registry)
		if err != nil {
			return err
		}
		if _, err = c.RegistryLogin(ctx, client.RegistryLoginOptions{ServerAddress: field(e.registry, "registry_url"), Username: user, Password: pass}); err != nil {
			return reject(409, "构建引擎无法验证镜像仓库凭据")
		}
	}
	return nil
}
