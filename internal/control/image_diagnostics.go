package control

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
)

const reportBudget = 500

var reportHealth = regexp.MustCompile(`\((healthy|unhealthy|health: starting)\)`)

type imageReport struct {
	Engine     string   `json:"engineId"`
	Version    string   `json:"version"`
	At         int64    `json:"observedAt"`
	Complete   bool     `json:"completeContainerList"`
	Errors     []string `json:"errors"`
	Containers []object `json:"containers"`
	Networks   []object `json:"networks"`
	Volumes    []object `json:"volumes"`
}

func readImageReport(ctx context.Context, c *client.Client) (*imageReport, error) {
	before, err := c.Info(ctx, client.InfoOptions{})
	if err != nil {
		return nil, err
	}
	if before.Info.ID == "" {
		return nil, errors.New("missing Engine identity")
	}
	containers, ce := c.ContainerList(ctx, client.ContainerListOptions{All: true, Limit: reportBudget + 1})
	networks, ne := c.NetworkList(ctx, client.NetworkListOptions{})
	volumes, ve := c.VolumeList(ctx, client.VolumeListOptions{})
	r := &imageReport{Engine: before.Info.ID, Version: before.Info.ServerVersion, Complete: ce == nil && len(containers.Items) <= reportBudget, Errors: []string{}, Containers: []object{}, Networks: []object{}, Volumes: []object{}}
	if ce != nil {
		containers.Items = nil
		r.Errors = append(r.Errors, "容器清单不可读")
	}
	if ne != nil {
		networks.Items = nil
		r.Errors = append(r.Errors, "网络清单不可读")
	}
	if ve != nil {
		volumes.Items = nil
		r.Errors = append(r.Errors, "卷清单不可读")
	}
	networkUsers := map[string][]string{}
	volumeUsers := map[string][]string{}
	writers := map[[2]string]bool{}
	missing := false
	for _, v := range containers.Items[:min(reportBudget, len(containers.Items))] {
		name := v.ID
		if len(v.Names) > 0 {
			name = strings.TrimPrefix(v.Names[0], "/")
		}
		row := object{"id": v.ID, "name": name, "imageId": v.ImageID, "state": v.State, "health": nil, "project": nil}
		if h := reportHealth.FindStringSubmatch(v.Status); h != nil {
			row["health"] = h[1]
		}
		if p, ok := v.Labels["com.docker.compose.project"]; ok {
			row["project"] = p
		}
		ports := []object{}
		for _, p := range v.Ports {
			port := object{"container": p.PrivatePort, "protocol": p.Type}
			if p.PublicPort != 0 {
				port["host"] = p.PublicPort
			}
			if p.IP.IsValid() {
				port["ip"] = p.IP.String()
			}
			ports = append(ports, port)
		}
		mounts := []object{}
		for _, m := range v.Mounts {
			mount := object{"type": m.Type, "target": m.Destination, "writable": m.RW, "name": nil}
			if m.Name != "" {
				mount["name"] = m.Name
			}
			mounts = append(mounts, mount)
			if m.Type == "volume" && m.Name != "" {
				key := [2]string{m.Name, name}
				if _, ok := writers[key]; !ok {
					volumeUsers[m.Name] = append(volumeUsers[m.Name], name)
				}
				writers[key] = writers[key] || m.RW
			}
		}
		nets := []object{}
		if v.Mounts == nil || v.NetworkSettings == nil || v.NetworkSettings.Networks == nil {
			missing = true
		}
		if v.NetworkSettings != nil {
			for _, k := range slices.Sorted(maps.Keys(v.NetworkSettings.Networks)) {
				n := v.NetworkSettings.Networks[k]
				if n == nil {
					missing = true
					continue
				}
				net := object{"id": n.NetworkID, "name": k, "ipv4": "", "ipv6": ""}
				if n.IPAddress.IsValid() {
					net["ipv4"] = n.IPAddress.String()
				}
				if n.GlobalIPv6Address.IsValid() {
					net["ipv6"] = n.GlobalIPv6Address.String()
				}
				nets = append(nets, net)
				networkUsers[n.NetworkID] = append(networkUsers[n.NetworkID], name)
			}
		}
		row["ports"], row["networks"], row["mounts"] = ports, nets, mounts
		r.Containers = append(r.Containers, row)
	}
	if missing {
		r.Complete = false
		r.Errors = append(r.Errors, "部分容器的挂载或网络信息不可读，引用清单不完整")
	}
	for _, n := range networks.Items[:min(reportBudget, len(networks.Items))] {
		subs := []object{}
		for _, p := range n.IPAM.Config {
			s := object{}
			if p.Subnet.IsValid() {
				s["subnet"] = p.Subnet.String()
			}
			if p.Gateway.IsValid() {
				s["gateway"] = p.Gateway.String()
			}
			subs = append(subs, s)
		}
		r.Networks = append(r.Networks, object{"id": n.ID, "name": n.Name, "driver": n.Driver, "scope": n.Scope, "subnets": subs, "containers": append([]string{}, networkUsers[n.ID]...)})
	}
	sizes := map[string]int64{}
	if slices.ContainsFunc(volumes.Items, func(v volume.Volume) bool { return v.UsageData == nil || v.UsageData.Size < 0 }) {
		du, e := c.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
		if e != nil {
			r.Errors = append(r.Errors, "卷用量不可读")
		} else {
			for _, v := range du.Volumes.Items {
				if v.UsageData != nil && v.UsageData.Size >= 0 {
					sizes[v.Name] = v.UsageData.Size
				}
			}
		}
	}
	for _, v := range volumes.Items[:min(reportBudget, len(volumes.Items))] {
		names := append([]string{}, volumeUsers[v.Name]...)
		consumers := []object{}
		for _, name := range names {
			consumers = append(consumers, object{"name": name, "writable": writers[[2]string{v.Name, name}]})
		}
		size, ok := sizes[v.Name]
		if v.UsageData != nil && v.UsageData.Size >= 0 {
			size, ok = v.UsageData.Size, true
		}
		row := object{"name": v.Name, "driver": v.Driver, "scope": v.Scope, "bytes": nil, "containers": names, "consumers": consumers}
		if ok && size <= 1<<53-1 {
			row["bytes"] = size
		}
		r.Volumes = append(r.Volumes, row)
	}
	if max(len(containers.Items), len(networks.Items), len(volumes.Items)) > reportBudget {
		r.Errors = append(r.Errors, "单类最多展示 500 项，当前报告不完整")
	}
	after, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		return nil, e
	}
	if after.Info.ID != r.Engine {
		return nil, errors.New("Engine identity changed")
	}
	r.At = now()
	return r, nil
}

type imageReportCache struct {
	calls singleflight.Group
	sync.Mutex
	recent map[string]*imageReport
}

func (cache *imageReportCache) sample(ctx context.Context, key string, read func(context.Context) (*imageReport, error)) (*imageReport, error) {
	ch := cache.calls.DoChan(key, func() (any, error) {
		cache.Lock()
		r := cache.recent[key]
		cache.Unlock()
		if r != nil && now()-r.At < 5000 {
			return r, nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		r, e := read(ctx)
		if e != nil {
			return nil, e
		}
		cache.Lock()
		defer cache.Unlock()
		if cache.recent == nil {
			cache.recent = map[string]*imageReport{}
		}
		var oldest string
		for k, v := range cache.recent {
			if now()-v.At >= 5000 {
				delete(cache.recent, k)
				continue
			}
			if oldest == "" || v.At < cache.recent[oldest].At {
				oldest = k
			}
		}
		if len(cache.recent) >= 96 {
			delete(cache.recent, oldest)
		}
		cache.recent[key] = r
		return r, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case v := <-ch:
		if v.Err != nil {
			return nil, v.Err
		}
		return v.Val.(*imageReport), nil
	}
}
func reportFailure(id string, err error) object {
	code, msg := "UNAVAILABLE", "服务器不存在、不可达或当前账号无法读取 Docker。"
	var channel *ssh.OpenChannelError
	switch {
	case errors.Is(err, transport.ErrChangedHostKey):
		code, msg = "HOST_KEY", "SSH 主机指纹与已确认值不一致，Docker 连接已中止"
	case errors.As(err, &channel):
		switch channel.Reason {
		case ssh.Prohibited:
			code, msg = "FORWARD_DENIED", "SSH 服务拒绝 Unix socket 转发，请核对转发策略"
		case ssh.UnknownChannelType:
			code, msg = "FORWARD_UNSUPPORTED", "SSH 服务不支持 Unix socket 转发"
		default:
			code, msg = "SOCKET_UNAVAILABLE", "无法连接 Docker socket，请核对 daemon、路径和权限"
			diagnostic := strings.ToLower(channel.Message)
			if strings.Contains(diagnostic, "permission denied") || strings.Contains(diagnostic, "access denied") {
				code, msg = "SOCKET_PERMISSION", "当前用户没有访问 Docker socket 的权限"
			}
		}
	case errdefs.IsPermissionDenied(err):
		code, msg = "ENGINE_PERMISSION", "Docker Engine 拒绝访问，请核对引擎授权"
	case err.Error() == "SSH 认证失败":
		code, msg = "SSH_AUTH", "Docker 连接的 SSH 凭据未通过认证"
	case err.Error() == "无法连接 SSH 主机":
		code, msg = "SSH_UNAVAILABLE", "Docker 所在服务器的 SSH 连接不可达"
	}
	return object{"serverId": id, "status": "UNAVAILABLE", "errorCode": code, "error": msg}
}
func (q *request) imageReportFor(id string) object {
	targets, e := q.sshTargets([]string{id})
	if e != nil {
		return reportFailure(id, e)
	}
	t := targets[0]
	key := dockerEndpoint(t)
	r, e := q.api.imageReports.sample(q.Context(), key, func(ctx context.Context) (*imageReport, error) {
		var report *imageReport
		reader := q.api.recoveryRequest(ctx)
		err := reader.withDockerSocket(ctx, t, func(d dockerendpoint.Dial) error {
			c, e := dockerendpoint.Open(t.Socket, d)
			if e != nil {
				return e
			}
			defer c.Close()
			report, e = readImageReport(ctx, c)
			return e
		})
		return report, err
	})
	if e != nil {
		return reportFailure(id, e)
	}
	current, e := q.sshTargets([]string{id})
	if e != nil {
		return reportFailure(id, e)
	}
	if dockerEndpoint(current[0]) != key {
		return reportFailure(id, errors.New("target changed"))
	}
	status := "OK"
	if len(r.Errors) > 0 {
		status = "PARTIAL"
	}
	return object{"serverId": id, "name": t.Name, "status": status, "report": r}
}
func (q *request) imageDiagnostics() (any, error) {
	b, e := q.body("serverIds")
	if e != nil {
		return nil, e
	}
	ids, e := fileIDs(b["serverIds"], false)
	if e != nil {
		return nil, e
	}
	if len(ids) > 20 {
		return nil, reject(400, "单次最多诊断20台服务器")
	}
	for _, v := range items(b["serverIds"]) {
		id, _ := v.(string)
		if !buildFilterID(id) {
			return nil, reject(400, "服务器编号无效")
		}
	}
	rows := make([]object, len(ids))
	var jobs errgroup.Group
	jobs.SetLimit(4)
	for i, id := range ids {
		jobs.Go(func() error { rows[i] = q.imageReportFor(id); return nil })
	}
	_ = jobs.Wait()
	return object{"servers": rows}, nil
}
