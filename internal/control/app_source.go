package control

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func appConfigured(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case object:
		return len(x) > 0
	}
	return true
}

// Use the same closed projection for dm material and live Engine inspection.
// The portable package deliberately has no raw HostConfig or host namespace.
func appProjectContainer(raw object) (object, error) {
	h, c, state := obj(raw["HostConfig"]), obj(raw["Config"]), obj(raw["State"])
	id, name := field(raw, "Id"), strings.TrimPrefix(field(raw, "Name"), "/")
	if h == nil || c == nil || !dockerinventory.ContainerID.MatchString(id) || !appResourceName.MatchString(name) || !slices.Contains([]string{"running", "exited", "created"}, field(state, "Status")) {
		return nil, errAppPackage
	}
	for _, key := range strings.Fields("Privileged AutoRemove PublishAllPorts ContainerIDFile Devices DeviceRequests CapAdd CapDrop SecurityOpt Links VolumesFrom ExtraHosts Sysctls GroupAdd DeviceCgroupRules Dns DnsOptions DnsSearch Ulimits StorageOpt Memory NanoCpus CpuQuota CpusetCpus MemoryReservation MemorySwap MemorySwappiness CpuPeriod CpuShares CpusetMems OomKillDisable OomScoreAdj PidsLimit BlkioWeight DeviceReadBps DeviceWriteBps DeviceReadIOps DeviceWriteIOps CgroupParent Init PortSpecs PidMode UTSMode UsernsMode") {
		if appConfigured(h[key]) {
			return nil, errAppPackage
		}
	}
	if !slices.Contains([]string{"", "private"}, field(h, "IpcMode")) || !slices.Contains([]string{"", "host", "private"}, field(h, "CgroupnsMode")) || !slices.Contains([]string{"", "runc"}, field(h, "Runtime")) || appConfigured(at(h, "LogConfig", "Config")) || (appConfigured(h["ShmSize"]) && h["ShmSize"] != float64(67108864)) || appConfigured(c["MacAddress"]) {
		return nil, errAppPackage
	}
	config := selectFields(c, appConfigFields...)
	for k, v := range config {
		if v == nil {
			delete(config, k)
		}
	}
	if config["Hostname"] == id[:12] {
		delete(config, "Hostname")
	}
	labels := object{}
	for k, v := range obj(c["Labels"]) {
		s, ok := v.(string)
		if !ok || k == "com.docker.swarm.service.id" && s != "" || k == transferOwnerLabel && strings.HasPrefix(s, "helper-") {
			return nil, errAppPackage
		}
		if appLabels(k) {
			labels[k] = v
		}
	}
	config["Labels"] = labels
	mode := field(h, "NetworkMode")
	if mode == "host" || strings.Contains(mode, ":") {
		return nil, errAppPackage
	}
	links := obj(at(raw, "NetworkSettings", "Networks"))
	networks := []any{}
	for _, n := range slices.Sorted(maps.Keys(links)) {
		ep := obj(links[n])
		if ep == nil || appConfigured(ep["Links"]) || appConfigured(ep["DriverOpts"]) {
			return nil, errAppPackage
		}
		for _, v := range obj(ep["IPAMConfig"]) {
			if appConfigured(v) {
				return nil, errAppPackage
			}
		}
		aliases := []any{}
		for _, a := range items(ep["Aliases"]) {
			if a != id && a != id[:12] {
				aliases = append(aliases, a)
			}
		}
		network := object{"name": n, "aliases": aliases}
		if n == mode {
			networks = append([]any{network}, networks...)
		} else {
			networks = append(networks, network)
		}
	}
	mounts := []any{}
	mounted := map[string]bool{}
	for _, v := range items(raw["Mounts"]) {
		r := obj(v)
		dst, kind, source := field(r, "Destination"), field(r, "Type"), ""
		if mounted[dst] || !appPath(dst) || !slices.Contains([]string{"", "rprivate"}, field(r, "Propagation")) {
			return nil, errAppPackage
		}
		mounted[dst] = true
		for _, flag := range strings.Split(field(r, "Mode"), ",") {
			if !slices.Contains([]string{"", "rw", "ro", "rprivate"}, flag) && !(kind == "volume" && flag == "z") {
				return nil, errAppPackage
			}
		}
		var spec object
		for _, specEntry := range items(h["Mounts"]) {
			if obj(specEntry)["Target"] == dst {
				spec = obj(specEntry)
			}
		}
		if spec["BindOptions"] != nil || spec["TmpfsOptions"] != nil || appConfigured(spec["Consistency"]) || spec["VolumeOptions"] != nil && !known(obj(spec["VolumeOptions"]), "NoCopy") {
			return nil, errAppPackage
		}
		switch kind {
		case "volume":
			source = field(r, "Name")
			kind = "anonymous"
			if spec["Source"] == source {
				kind = "named"
			}
			for _, v := range items(h["Binds"]) {
				b, _ := v.(string)
				if b == source+":"+dst || strings.HasPrefix(b, source+":"+dst+":") {
					kind = "named"
				}
			}
		case "tmpfs":
		case "bind":
			source = field(r, "Source")
		default:
			return nil, errAppPackage
		}
		mounts = append(mounts, object{"target": dst, "kind": kind, "source": source, "rw": r["RW"] != false})
	}
	tmpfs := obj(h["Tmpfs"])
	for _, dst := range slices.Sorted(maps.Keys(tmpfs)) {
		if appConfigured(tmpfs[dst]) {
			return nil, errAppPackage
		}
		if !mounted[dst] {
			mounts = append(mounts, object{"target": dst, "kind": "tmpfs", "source": "", "rw": true})
			mounted[dst] = true
		}
	}
	for dst := range obj(c["Volumes"]) {
		if !mounted[dst] {
			return nil, errAppPackage
		}
	}
	ports := []any{}
	bindings := obj(h["PortBindings"])
	for _, port := range slices.Sorted(maps.Keys(bindings)) {
		for _, binding := range items(bindings[port]) {
			p := obj(binding)
			ports = append(ports, object{"port": port, "ip": field(p, "HostIp"), "host": field(p, "HostPort")})
		}
	}
	restart := obj(h["RestartPolicy"])
	if restart == nil {
		restart = object{"Name": "no", "MaximumRetryCount": 0}
	}
	return object{"id": id, "name": name, "image": raw["Image"], "running": state["Running"] == true, "config": config, "ports": ports, "mounts": mounts, "networks": networks, "restart": restart, "readonlyRoot": h["ReadonlyRootfs"] == true}, nil
}

func (q *request) backupAppPreview() (any, error) {
	b, err := q.body("name", "ids", "volumes", "offline", "quiesced")
	if err != nil {
		return nil, err
	}
	name := field(b, "name")
	delete(b, "name")
	if !validText(name, 1, 100) || len(items(b["ids"])) < 1 || len(items(b["ids"])) > 20 || items(b["volumes"]) == nil || len(items(b["volumes"])) > 64 || !appBool(b["offline"]) || !appBool(b["quiesced"]) {
		return nil, reject(400, "应用备份参数无效")
	}
	for _, key := range []string{"ids", "volumes"} {
		seen := map[string]bool{}
		for _, v := range items(b[key]) {
			id, _ := v.(string)
			if seen[id] || key == "ids" && !dockerinventory.ContainerID.MatchString(id) || key == "volumes" && !appResourceName.MatchString(id) {
				return nil, reject(400, "所选容器或卷无效")
			}
			seen[id] = true
		}
	}
	t, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 2*time.Minute)
	defer cancel()
	var preview object
	err = q.runtimeDocker(t, "无法读取应用备份来源", func(c *client.Client, engine string) error {
		m, pin, blocks, err := appCapturePlan(ctx, c, engine, b, true)
		if err != nil {
			return reject(409, "无法核验来源配置、网络、挂载或镜像身份")
		}
		preview = object{"source": appSummary(m), "fingerprint": pin, "engine": engine, "blocks": blocks}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return q.saveAppPlan(t, object{"kind": "BACKUP", "name": name, "options": b}, preview)
}

func appCapturePlan(ctx context.Context, c *client.Client, engine string, input object, estimate bool) (object, string, []string, error) {
	all, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil || len(all.Items) > 3000 {
		return nil, "", nil, errAppPackage
	}
	containers, images, networks, volumes := []any{}, []any{}, []any{}, []any{}
	// A daemon can return containers in a different order between reads.
	slices.SortFunc(all.Items, func(a, b container.Summary) int { return strings.Compare(a.ID, b.ID) })
	sizes := map[string]int64{}
	var identities []any
	blocks := []string{}
	named := map[string]bool{}
	for _, v := range items(input["ids"]) {
		id, _ := v.(string)
		d, err := c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		var raw object
		if err != nil || d.Container.ID != id || json.Unmarshal(d.Raw, &raw) != nil {
			return nil, "", nil, errAppPackage
		}
		projected, err := appProjectContainer(raw)
		if err != nil {
			return nil, "", nil, err
		}
		containers = append(containers, projected)
		identities = append(identities, []any{id, at(raw, "State", "StartedAt"), at(raw, "State", "FinishedAt"), raw["RestartCount"]})
		for _, entry := range items(projected["mounts"]) {
			m := obj(entry)
			if m["kind"] == "named" {
				named[field(m, "source")] = true
			}
		}
	}
	seenImage, seenNet, seenVol := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, entry := range containers {
		item := obj(entry)
		id := field(item, "image")
		if !seenImage[id] {
			im, err := c.ImageInspect(ctx, id)
			if err != nil || im.ID != id || im.Os != "linux" {
				return nil, "", nil, errAppPackage
			}
			images = append(images, object{"id": id, "platform": strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/")})
			seenImage[id] = true
		}
		for _, v := range items(item["networks"]) {
			name := field(obj(v), "name")
			if seenNet[name] {
				continue
			}
			seenNet[name] = true
			inspection, err := c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
			net := inspection.Network
			if err != nil || net.ID == "" || net.Name != name || name != "bridge" && name != "none" && len(net.Options) > 0 {
				return nil, "", nil, errAppPackage
			}
			identities = append(identities, net.ID)
			networks = append(networks, object{"name": name, "driver": net.Driver, "internal": net.Internal})
		}
		for _, v := range items(item["mounts"]) {
			r := obj(v)
			if r["kind"] != "named" && r["kind"] != "anonymous" {
				continue
			}
			name := field(r, "source")
			if seenVol[name] {
				continue
			}
			seenVol[name] = true
			inspection, err := c.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
			vol := inspection.Volume
			if err != nil || vol.Name != name {
				return nil, "", nil, errAppPackage
			}
			if estimate && vol.UsageData != nil && vol.UsageData.Size >= 0 {
				sizes[name] = vol.UsageData.Size
			}
			copyable := named[name] && vol.Driver == "local" && vol.Scope == "local" && len(vol.Options) == 0
			identities = append(identities, []any{name, vol.CreatedAt})
			consumers := []object{}
			writers := []string{}
			for _, u := range all.Items {
				uses, writable := false, false
				for _, mount := range u.Mounts {
					if mount.Type == "volume" && mount.Name == name {
						uses, writable = true, writable || mount.RW
					}
				}
				if uses {
					who := u.ID
					if len(u.Names) > 0 {
						who = strings.TrimPrefix(u.Names[0], "/")
					}
					consumers = append(consumers, object{"name": who, "state": string(u.State), "writable": writable})
					if writable {
						if !slices.Contains([]string{"created", "exited", "dead"}, string(u.State)) {
							writers = append(writers, who)
						}
						if slices.Contains(items(input["volumes"]), any(name)) {
							current, err := c.ContainerInspect(ctx, u.ID, client.ContainerInspectOptions{})
							if err != nil || current.Container.ID != u.ID || current.Container.State == nil {
								return nil, "", nil, errAppPackage
							}
							w := current.Container
							if w.State.Running && !slices.Contains(writers, who) {
								writers = append(writers, who)
							}
							identities = append(identities, []any{u.ID, w.RestartCount, w.State.StartedAt, w.State.FinishedAt})
						}
					}
				}
			}
			slices.Sort(writers)
			slices.SortFunc(consumers, func(a, b object) int { return strings.Compare(field(a, "name"), field(b, "name")) })
			volumes = append(volumes, object{"name": name, "driver": vol.Driver, "copyable": copyable, "writers": writers, "consumers": consumers})
			if slices.Contains(items(input["volumes"]), any(name)) {
				if !copyable {
					blocks = append(blocks, name+" 仅支持映射")
				}
				if len(writers) > 0 {
					blocks = append(blocks, name+" 正被写入："+strings.Join(writers, "、"))
				}
				if input["quiesced"] != true {
					blocks = append(blocks, "请确认已安排停写窗口")
				}
			}
		}
	}
	for _, v := range items(input["volumes"]) {
		name, _ := v.(string)
		if !seenVol[name] {
			return nil, "", nil, errAppPackage
		}
	}
	m := object{"version": 1, "engine": engine, "created": 0, "containers": containers, "images": images, "networks": networks, "volumes": volumes}
	var normalized object
	if json.Unmarshal([]byte(encode(m)), &normalized) != nil || validateAppManifest(normalized) != nil {
		return nil, "", nil, errAppPackage
	}
	// Usage is advisory. Do not invalidate the executable plan solely because
	// the estimate changes or the daemon cannot serve /system/df.
	pin := selectionHash([]any{normalized, input, identities})
	if estimate {
		if len(sizes) < len(volumes) {
			usage, err := c.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
			if err == nil {
				for _, vol := range usage.Volumes.Items {
					if vol.UsageData != nil && vol.UsageData.Size >= 0 {
						sizes[vol.Name] = vol.UsageData.Size
					}
				}
			}
		}
		for _, item := range items(normalized["volumes"]) {
			v := obj(item)
			if size, ok := sizes[field(v, "name")]; ok && size <= 1<<53-1 {
				v["estimatedBytes"] = size
			}
		}
	}
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.ID != engine {
		return nil, "", nil, errAppPackage
	}
	return normalized, pin, blocks, nil
}
