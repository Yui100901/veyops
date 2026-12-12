package control

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

type restorePort struct {
	Port string `json:"port"`
	IP   string `json:"ip"`
	Host string `json:"host"`
}
type restoreMount struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Target string `json:"target"`
	RW     bool   `json:"rw"`
}
type restoreNetRef struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases"`
}
type restoreContainer struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Image        string                  `json:"image"`
	Running      bool                    `json:"running"`
	ReadonlyRoot bool                    `json:"readonlyRoot"`
	Config       container.Config        `json:"config"`
	Restart      container.RestartPolicy `json:"restart"`
	Ports        []restorePort           `json:"ports"`
	Mounts       []restoreMount          `json:"mounts"`
	Networks     []restoreNetRef         `json:"networks"`
}
type restoreNetwork struct {
	Name     string `json:"name"`
	Driver   string `json:"driver"`
	Internal bool   `json:"internal"`
}
type restoreArchive struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}
type restoreVolume struct {
	Name     string          `json:"name"`
	Driver   string          `json:"driver"`
	Copyable bool            `json:"copyable"`
	Archive  *restoreArchive `json:"archive"`
	Tree     object          `json:"tree"`
}
type restoreManifest struct {
	Engine     string             `json:"engine"`
	Containers []restoreContainer `json:"containers"`
	Images     []importImage      `json:"images"`
	Volumes    []restoreVolume    `json:"volumes"`
	Networks   []restoreNetwork   `json:"networks"`
}
type restoreOptions struct {
	Prefix     string                 `json:"prefix"`
	Start      bool                   `json:"start"`
	Empty      bool                   `json:"empty"`
	NetworkMap map[string]string      `json:"networkMap"`
	VolumeMap  map[string]string      `json:"volumeMap"`
	BindMap    map[string]string      `json:"bindMap"`
	PortMap    map[string]restorePort `json:"portMap"`
}

func (o restoreOptions) network(name string) string {
	if v := o.NetworkMap[name]; v != "" {
		return v
	}
	return name
}
func (o restoreOptions) name(name string) string {
	if o.Prefix != "" {
		return o.Prefix + "-" + name
	}
	return name
}
func restorePortKey(c string, p restorePort) string {
	return strings.Join([]string{c, p.Port, p.IP, p.Host}, "/")
}
func (o restoreOptions) port(name string, p restorePort) restorePort {
	if v, ok := o.PortMap[restorePortKey(name, p)]; ok {
		p.IP = v.IP
		p.Host = v.Host
	}
	return p
}

func readRestoreOptions(o object) (restoreOptions, error) {
	var result restoreOptions
	invalid := reject(400, "应用恢复选项或资源映射无效")
	if json.Unmarshal([]byte(encode(o)), &result) != nil {
		return result, invalid
	}
	if _, ok := o["prefix"].(string); !ok || len(result.Prefix) > 31 || result.Prefix != "" && !appResourceName.MatchString(result.Prefix) {
		return result, invalid
	}
	for _, k := range []string{"start", "empty"} {
		if _, ok := o[k].(bool); !ok {
			return result, invalid
		}
	}
	for _, k := range []string{"networkMap", "volumeMap", "bindMap"} {
		m := obj(o[k])
		if k == "networkMap" && o[k] == nil {
			continue
		}
		if m == nil || len(m) > 64 {
			return result, invalid
		}
		valid := appResourceName.MatchString
		if k == "bindMap" {
			valid = appPath
		}
		for a, b := range m {
			v, ok := b.(string)
			if !ok || !valid(a) || !valid(v) {
				return result, invalid
			}
		}
	}
	for k, v := range result.PortMap {
		entry := obj(obj(o["portMap"])[k])
		ip, ok := entry["ip"].(string)
		addr, err := netip.ParseAddr(ip)
		n, e := strconv.ParseUint(v.Host, 10, 16)
		if len(entry) != 2 || !ok || ip != "" && (err != nil || addr.Zone() != "") || e != nil || n == 0 || strconv.Itoa(int(n)) != v.Host {
			return result, invalid
		}
	}
	return result, nil
}

func (q *request) restoreAppPreview() (any, error) {
	host, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	options, err := q.body("packageId", "prefix", "start", "empty", "networkMap", "volumeMap", "bindMap", "portMap")
	if err != nil {
		return nil, err
	}
	pkg := field(options, "packageId")
	delete(options, "packageId")
	return q.previewAppRestore(host, pkg, options, nil)
}

func (q *request) failedAppRestore(id, actor string) (object, error) {
	rows, err := q.rows(`select p.* from docker_app_transfers p join tasks t on t.id=p.task_id
 where p.id=? and t.status in ('FAILED','PARTIAL_FAILED','NEEDS_ATTENTION','CANCELLED','TIMED_OUT')`, id)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, reject(409, "原任务须处于已终止的失败状态")
	}
	row := rows[0]
	if actor == "" || row["actor_id"] != actor {
		return nil, reject(403, "只能重试自己的恢复任务")
	}
	if row["kind"] != "RESTORE" {
		return nil, reject(409, "仅可重试已终止的恢复任务")
	}
	return row, nil
}

func (q *request) retryAppPreview() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if _, err = q.body(); err != nil {
		return nil, err
	}
	prior, err := q.failedAppRestore(id, q.user.ID)
	if err != nil {
		return nil, err
	}
	input, err := parseObject(prior["request_json"])
	if err != nil || input["kind"] != "RESTORE" || input["packageId"] != prior["package_id"] {
		return nil, reject(409, "原任务配置无效")
	}
	return q.previewAppRestore(field(prior, "server_id"), field(prior, "package_id"), obj(input["options"]), prior)
}

func (q *request) previewAppRestore(host, pkg string, options, prior object) (any, error) {
	if uuid.Validate(pkg) != nil {
		return nil, reject(400, "备份包标识无效")
	}
	opts, err := readRestoreOptions(options)
	if err != nil {
		return nil, err
	}
	servers, err := q.sshTargets([]string{host})
	if err != nil {
		return nil, err
	}
	target := servers[0]
	if prior != nil && prior["endpoint"] != fleetEndpoint(target) {
		return nil, reject(409, "原任务连接身份已变化")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Minute)
	defer cancel()
	dir, err := appWorkDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	// Workers already own an SSH slot while waiting to open the package.
	// Release the archive slot before acquiring SSH in the opposite order.
	manifest, err := func() (object, error) {
		select {
		case q.api.archiveSlots <- struct{}{}:
			defer func() { <-q.api.archiveSlots }()
		default:
			return nil, reject(429, "其他归档正在校验")
		}
		return q.openAppPackage(ctx, pkg, dir)
	}()
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return nil, p
		}
		return nil, reject(409, "备份包无法验证，请核对文件和密钥")
	}
	verify := func() error {
		if err := q.authorize(operator, false); err != nil {
			return err
		}
		cur, err := q.sshTargets([]string{host})
		if err != nil {
			return err
		}
		if fleetEndpoint(cur[0]) != fleetEndpoint(target) {
			return reject(409, "原任务连接身份已变化")
		}
		return nil
	}
	if err = verify(); err != nil {
		return nil, err
	}
	id := uuid.NewString()
	var plan *appRestorePlan
	r := *q
	r.Request = q.Request.WithContext(ctx)
	err = r.runtimeDockerTimeout(target, "无法核对恢复目标", time.Minute, func(c *client.Client, engine string) error {
		if prior != nil && prior["engine_id"] != engine {
			return reject(409, "原任务引擎身份已变化")
		}
		var e error
		plan, e = planAppRestore(ctx, c, manifest, options, opts, id, engine, field(prior, "id"))
		return e
	})
	if err != nil {
		return nil, err
	}
	if err = verify(); err != nil {
		return nil, err
	}
	input := object{"kind": "RESTORE", "packageId": pkg, "options": options}
	if prior != nil {
		input["retryOf"] = prior["id"]
	}
	return q.saveAppPlan(target, input, plan.preview)
}

type appRestorePlan struct {
	manifest          restoreManifest
	opts              restoreOptions
	owner             string
	preview           object
	blocks            []string
	networks, volumes map[string]string
	volumeNames       map[string]string
}

func restoreVolumeIdentity(v volume.Volume) string {
	return selectionHash([]any{v.Name, v.Driver, v.Scope, v.CreatedAt, v.Options, v.Labels})
}
func restoreBindChoices(list []container.Summary) map[string]bool {
	binds := map[string]bool{}
	for _, live := range list {
		for _, v := range live.Mounts {
			if v.Type != "bind" || !appPath(v.Source) || strings.HasSuffix(v.Source, ".sock") {
				continue
			}
			for _, prefix := range []string{"/opt/", "/srv/", "/mnt/", "/data/"} {
				if strings.HasPrefix(v.Source, prefix) {
					binds[v.Source] = binds[v.Source] || v.RW
					break
				}
			}
		}
	}
	return binds
}

type restorePublishedPort struct {
	ip                   netip.Addr
	host, protocol, name string
}

func (b restorePublishedPort) overlaps(p restorePort) bool {
	_, protocol, _ := strings.Cut(p.Port, "/")
	if b.host != p.Host || b.protocol != protocol {
		return false
	}
	ip, _ := netip.ParseAddr(p.IP)
	return !ip.IsValid() || ip.IsUnspecified() || !b.ip.IsValid() || b.ip.IsUnspecified() || ip.Unmap() == b.ip.Unmap()
}
func restorePublished(ctx context.Context, c *client.Client, list []container.Summary) ([]restorePublishedPort, error) {
	var ports []restorePublishedPort
	for _, live := range list {
		name := live.ID
		if len(live.Names) > 0 {
			name = live.Names[0]
		}
		if live.State == "exited" || live.State == "created" || live.State == "dead" {
			r, err := c.ContainerInspect(ctx, live.ID, client.ContainerInspectOptions{})
			if err != nil || r.Container.ID != live.ID || r.Container.HostConfig == nil {
				return nil, reject(409, "无法核对已停止容器的端口")
			}
			for key, bindings := range r.Container.HostConfig.PortBindings {
				for _, p := range bindings {
					if p.HostPort != "" && p.HostPort != "0" {
						ports = append(ports, restorePublishedPort{p.HostIP, p.HostPort, string(key.Proto()), name})
					}
				}
			}
		}
		for _, p := range live.Ports {
			if p.PublicPort != 0 {
				ports = append(ports, restorePublishedPort{p.IP, strconv.Itoa(int(p.PublicPort)), p.Type, name})
			}
		}
	}
	return ports, nil
}
func restoreNetworkMatches(n network.Network, s restoreNetwork) bool {
	return n.ID != "" && n.Driver == s.Driver && n.Internal == s.Internal && n.Scope == "local" && (s.Name == "bridge" || s.Name == "none" || len(n.Options) == 0)
}

// Compute the same facts at preview and immediately before delivery. Neither
// the portable container config nor the volume/network snapshots are public.
func planAppRestore(ctx context.Context, c *client.Client, manifest, options object, o restoreOptions, owner, engine, prior string) (*appRestorePlan, error) {
	p := &appRestorePlan{owner: owner, opts: o, networks: map[string]string{}, volumes: map[string]string{}, volumeNames: map[string]string{}, blocks: []string{}}
	if json.Unmarshal([]byte(encode(manifest)), &p.manifest) != nil || len(p.manifest.Images) == 0 || len(p.manifest.Containers) == 0 {
		return nil, reject(409, "备份清单格式无效")
	}
	m := p.manifest
	if engine == "" || m.Engine == engine {
		return nil, reject(409, "请选择与源引擎不同的目标")
	}
	platform, err := imageEnginePlatform(ctx, c)
	if err != nil {
		return nil, err
	}
	all, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	nets, err := c.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	vols, err := c.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, err
	}
	if len(vols.Warnings) != 0 {
		return nil, reject(409, "目标卷清单不完整")
	}
	remains := func(labels map[string]string) bool {
		v := labels[transferOwnerLabel]
		return prior != "" && (v == prior || v == "helper-"+prior)
	}
	residue := reject(409, "原任务仍有候选资源，请先清理并重新核对")
	for _, live := range all.Items {
		if remains(live.Labels) {
			return nil, residue
		}
		if strings.HasPrefix(m.Engine, "dm-v1:") && slices.ContainsFunc(m.Containers, func(s restoreContainer) bool { return s.ID == live.ID }) {
			return nil, reject(409, "目标仍包含 dm 包中的源容器，请选择独立目标")
		}
	}
	for _, n := range nets.Items {
		if remains(n.Labels) {
			return nil, residue
		}
	}
	volumes := map[string]volume.Volume{}
	for _, v := range vols.Items {
		if remains(v.Labels) {
			return nil, residue
		}
		if _, ok := volumes[v.Name]; ok {
			return nil, reject(409, "卷名称不唯一")
		}
		volumes[v.Name] = v
	}
	binds := restoreBindChoices(all.Items)
	warnings := []string{"容器可写层和 bind 文件由外部提供。网络地址由目标引擎分配。"}
	actions := []object{}
	add := func(k, n, a string) { actions = append(actions, object{"kind": k, "name": n, "action": a}) }
	block := func(reason string) { p.blocks = append(p.blocks, reason) }
	facts := []any{engine, platform.name(), manifest, options, owner}
	allowed := map[string]bool{}
	for _, source := range m.Containers {
		for _, binding := range source.Ports {
			allowed[restorePortKey(source.Name, binding)] = true
		}
	}
	for key := range o.PortMap {
		if !allowed[key] {
			return nil, reject(400, "端口映射不属于此包")
		}
	}
	var ports []restorePublishedPort
	if len(allowed) > 0 {
		ports, err = restorePublished(ctx, c, all.Items)
		if err != nil {
			return nil, err
		}
	}
	for _, im := range m.Images {
		live, err := inspectOptional(ctx, c, im.ID)
		if err != nil {
			return nil, err
		}
		osName, rest, _ := strings.Cut(im.Platform, "/")
		arch, variant, _ := strings.Cut(rest, "/")
		if platform.os != osName || platform.arch != arch || !supportsVariant(arch, variant, platform.variant) {
			block("平台不匹配：" + im.Platform + " → " + platform.name())
		}
		var present any
		if live.ID == "" {
			if im.Archive.File == "" {
				block("缺少镜像 " + im.ID + "，请在目标端准备该 ID 或重新生成离线包")
			}
			add("image", im.ID, "导入离线镜像")
		} else {
			if !restoreImageMatches(live, im) {
				block("目标镜像身份或平台不一致：" + im.ID)
			}
			present = live.ID
			add("image", im.ID, "复用固定 ID")
		}
		facts = append(facts, []any{im.ID, present})
	}
	dests := map[string]bool{}
	builtin := func(n string) bool { return slices.Contains([]string{"bridge", "none", "host", "default"}, n) }
	for _, key := range slices.Sorted(maps.Keys(o.NetworkMap)) {
		if !slices.ContainsFunc(m.Networks, func(n restoreNetwork) bool { return n.Name == key }) {
			block("清单中没有源网络：" + key)
		}
	}
	for _, n := range m.Networks {
		dest := o.network(n.Name)
		if dest != n.Name && (builtin(n.Name) || builtin(dest)) {
			block("内置网络无法映射：" + n.Name + " → " + dest)
		}
		if dests[dest] {
			block("多个源网络指向同一目标网络：" + dest)
		}
		dests[dest] = true
		var existing *network.Network
		for i := range nets.Items {
			if nets.Items[i].Name == dest {
				if existing != nil {
					block("目标网络名称不唯一：" + dest)
				}
				existing = &nets.Items[i].Network
			}
		}
		if existing != nil {
			p.networks[dest] = existing.ID
			facts = append(facts, []any{dest, existing.ID, existing.Driver, existing.Internal, existing.Options})
			if !restoreNetworkMatches(*existing, n) {
				block("目标网络不兼容：" + dest)
			}
			add("network", n.Name, "复用网络 "+dest)
		} else {
			facts = append(facts, []any{dest, nil, nil, nil, nil})
			if n.Name == "bridge" || n.Name == "none" {
				block("缺少默认网络 " + n.Name)
			}
			add("network", n.Name, "创建独立 bridge 网络 "+dest)
		}
	}
	for i, v := range m.Volumes {
		dest := o.VolumeMap[v.Name]
		mapped := dest != ""
		if !mapped {
			dest = "veyops-move-" + owner + "-" + strconv.Itoa(i)
		}
		p.volumeNames[v.Name] = dest
		live, ok := volumes[dest]
		if ok {
			p.volumes[dest] = restoreVolumeIdentity(live)
			facts = append(facts, []any{dest, live.Driver, live.CreatedAt, live.Options, live.Labels})
		} else {
			facts = append(facts, []any{dest, nil, nil, nil, nil})
		}
		action := "仅配置，创建空卷 "
		if mapped {
			if v.Archive != nil {
				block("已复制的数据只能恢复到独立新卷：" + v.Name)
			}
			if !ok || live.Driver != v.Driver {
				block("外部卷映射缺失或驱动不同：" + v.Name)
			}
			action = "使用外部数据 "
		} else {
			if ok {
				block("预定的新卷已被占用：" + dest)
			}
			if v.Archive == nil && (!o.Empty || v.Driver != "local" || !v.Copyable) {
				block(v.Name + " 缺少业务数据，请明确映射已有卷或为支持的本地命名卷选择仅恢复配置")
			}
			if _, exists := volumes[v.Name]; exists {
				warnings = append(warnings, "目标已有同名卷 "+v.Name+"，另建 "+dest)
			}
			if v.Archive != nil {
				action = "复制并核验到 "
			}
		}
		add("volume", v.Name, action+dest)
	}
	for _, source := range m.Containers {
		name := o.name(source.Name)
		if !appResourceName.MatchString(name) || len(source.Networks) == 0 {
			return nil, reject(409, "目标容器名称或网络无效")
		}
		for _, live := range all.Items {
			if slices.Contains(live.Names, "/"+name) {
				block("容器名称冲突：" + name)
			}
		}
		for _, port := range source.Ports {
			b := o.port(source.Name, port)
			for _, live := range ports {
				if live.overlaps(b) {
					block("端口冲突：" + b.Host + " · " + live.name)
					break
				}
			}
			ip, _ := netip.ParseAddr(b.IP)
			_, proto, _ := strings.Cut(b.Port, "/")
			ports = append(ports, restorePublishedPort{ip, b.Host, proto, name})
			host := b.IP
			if host == "" {
				host = "*"
			}
			add("port", name+" · "+b.Port, host+":"+b.Host)
		}
		for _, v := range source.Mounts {
			if v.Kind == "bind" {
				dest := o.BindMap[v.Source]
				writable, ok := binds[dest]
				if !ok || v.RW && !writable {
					block("请将 bind " + v.Source + " 映射到目标已授权且权限匹配的路径")
				}
				facts = append(facts, []any{v.Source, dest, writable})
			}
		}
		action := "创建并保持停止"
		if o.Start && source.Running {
			action = "创建，启动并核验健康"
		}
		add("container", name, action)
	}
	p.preview = object{
		"id": owner, "engine": engine, "platform": platform.name(),
		"fingerprint": selectionHash(append(facts, p.blocks)),
		"actions":     actions, "blocks": p.blocks, "warnings": warnings,
		"bindOptions":   append([]string{}, slices.Sorted(maps.Keys(binds))...),
		"volumeOptions": append([]string{}, slices.Sorted(maps.Keys(volumes))...),
	}
	return p, nil
}
func restoreImageMatches(live client.ImageInspectResult, im importImage) bool {
	return live.ID == im.ID && strings.TrimSuffix(live.Os+"/"+live.Architecture+"/"+live.Variant, "/") == im.Platform
}
