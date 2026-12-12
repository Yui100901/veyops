package control

import (
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/distribution/reference"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

type imageSelection struct {
	server, id, ref string
}

type imageBatch struct {
	operation, newRef, destination, directory, review, registry string
	selections                                                  []imageSelection
	targets                                                     []string
	container                                                   object
}

func imageNamed(ref string, requireTag bool) (reference.Named, error) {
	if !validText(ref, 1, 512) || dockerinventory.ImageID.MatchString(ref) {
		return nil, reject(400, "请填写有效的镜像仓库和标签或摘要")
	}
	n, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return nil, reject(400, "镜像引用格式无效")
	}
	if d, ok := n.(reference.Digested); ok {
		if requireTag || !dockerinventory.ImageID.MatchString(d.Digest().String()) {
			return nil, reject(400, "镜像摘要无效或需要明确标签")
		}
	} else if _, ok := n.(reference.Tagged); requireTag && !ok {
		return nil, reject(400, "请指定明确标签")
	}
	return n, nil
}

func (q *request) imageBatch(preview bool) (imageBatch, error) {
	var b imageBatch
	o, err := q.body("operation", "images", "references", "targetServerIds", "destination", "directory", "registryId", "deleteReview", "newReference", "container")
	if err != nil {
		return b, err
	}
	b.operation = field(o, "operation")
	if preview && b.operation != "DELETE" {
		return b, reject(400, "请选择删除镜像")
	}
	allowed := []string{"operation", "images"}
	switch b.operation {
	case "PULL":
		allowed = []string{"operation", "references", "targetServerIds", "registryId"}
	case "PUSH":
		allowed = append(allowed, "registryId")
	case "MIGRATE":
		allowed = append(allowed, "targetServerIds")
	case "EXPORT":
		b.destination = field(o, "destination")
		allowed = append(allowed, "destination")
		switch b.destination {
		case "SERVER_DIRECTORY":
			allowed = append(allowed, "targetServerIds", "directory")
			b.directory = field(o, "directory")
			if !validExportDir(b.directory) {
				return b, reject(400, "请填写有效的服务器导出目录")
			}
		case "DOWNLOAD":
		default:
			return b, reject(400, "导出位置无效")
		}
	case "DELETE":
		if !preview {
			allowed = append(allowed, "deleteReview")
			b.review = field(o, "deleteReview")
			if !targetDigest.MatchString(b.review) {
				return b, reject(400, "请先预览删除范围")
			}
		}
	case "TAG":
		allowed = append(allowed, "newReference")
		b.newRef = field(o, "newReference")
		if _, err := imageNamed(b.newRef, true); err != nil {
			return b, err
		}
	case "UNTAG":
	case "CREATE_CONTAINER":
		allowed = append(allowed, "container")
	default:
		return b, reject(400, "镜像操作无效")
	}
	for k := range o {
		if !slices.Contains(allowed, k) {
			return b, reject(400, "镜像操作包含不适用的参数")
		}
	}
	if _, ok := o["registryId"]; ok || b.operation == "PUSH" {
		b.registry = field(o, "registryId")
		if _, err := uuid.Parse(b.registry); len(b.registry) != 36 || err != nil {
			return b, reject(400, "请选择有效镜像仓库")
		}
	}
	if raw, ok := o["targetServerIds"]; ok || b.operation == "MIGRATE" || b.operation == "PULL" {
		b.targets, err = targetStrings(raw, false)
		if err != nil || len(b.targets) == 0 || len(b.targets) > 20 || len(b.targets) != len(items(raw)) {
			return b, reject(400, "请选择 1 至 20 台不同的目标服务器")
		}
	}
	selected := items(o["images"])
	if b.operation == "PULL" {
		selected = items(o["references"])
	}
	if len(selected) == 0 || len(selected) > 20 || len(selected)*len(b.targets) > 100 {
		return b, reject(400, "每批请选择 1 至 20 个镜像，镜像和目标服务器组合不得超过 100 个")
	}
	if (b.operation == "TAG" || b.operation == "CREATE_CONTAINER") && len(selected) != 1 {
		return b, reject(400, "此操作需选择一个镜像")
	}
	seen := map[string]bool{}
	for _, v := range selected {
		var sel imageSelection
		if b.operation == "PULL" {
			sel.ref, _ = v.(string)
		} else {
			entry := obj(v)
			if len(selectFields(entry, "serverId", "imageId", "reference")) != len(entry) {
				return b, reject(400, "镜像选择包含未知参数")
			}
			sel.server, sel.id = field(entry, "serverId"), field(entry, "imageId")
			if _, err := uuid.Parse(sel.server); err != nil || len(sel.server) != 36 || !dockerinventory.ImageID.MatchString(sel.id) {
				return b, reject(400, "请选择服务器和完整的镜像 ID")
			}
			if b.operation == "MIGRATE" && slices.Contains(b.targets, sel.server) {
				return b, reject(400, "迁移目标不能包含来源服务器")
			}
			sel.ref = sel.id
			if _, has := entry["reference"]; has {
				sel.ref = field(entry, "reference")
			}
		}
		explicit := b.operation == "PUSH" || b.operation == "UNTAG"
		key := sel.id
		if explicit || sel.id == "" || sel.ref != sel.id {
			n, err := imageNamed(sel.ref, explicit)
			if err != nil {
				return b, err
			}
			if b.operation != "DELETE" {
				key = canonicalImage(reference.TagNameOnly(n).String())
			}
		}
		key = sel.server + "|" + key
		if seen[key] {
			return b, reject(400, "所选镜像重复")
		}
		seen[key] = true
		b.selections = append(b.selections, sel)
	}
	if b.operation == "CREATE_CONTAINER" {
		b.container, err = q.imageContainerInput(obj(o["container"]), b.selections[0])
		if err != nil {
			return b, err
		}
	}
	return b, nil
}

var imagePortInput = regexp.MustCompile(`^(?:(?:([0-9.]+)|\[([0-9A-Fa-f:]+)\]):)?([0-9]{1,5}):([0-9]{1,5})(?:/(tcp|udp))?$`)
var imageEnvInput = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=[^\x00\r\n]*$`)

// Store a closed set of Docker options. Host paths, raw HostConfig and
// caller-supplied labels must never be accepted into the worker snapshot.
func (q *request) imageContainerInput(o object, sel imageSelection) (object, error) {
	name := field(o, "name")
	start, ok := o["start"].(bool)
	if !ok || !newContainerName.MatchString(name) || len(o) != 5 {
		return nil, reject(400, "容器名称或配置无效")
	}
	for k, limit := range map[string]int{"ports": 32, "volumes": 16, "env": 64} {
		if v, ok := o[k].([]any); !ok || len(v) > limit {
			return nil, reject(400, "容器配置列表无效或超出上限")
		}
	}
	bindings := network.PortMap{}
	used := map[string]bool{}
	for _, v := range items(o["ports"]) {
		s, _ := v.(string)
		m := imagePortInput.FindStringSubmatch(s)
		if m == nil || len(s) > 100 {
			return nil, reject(400, "请按 [地址:]宿主端口:容器端口[/tcp 或 /udp] 填写端口")
		}
		addr := netip.MustParseAddr("127.0.0.1")
		if m[1] != "" || m[2] != "" {
			var err error
			addr, err = netip.ParseAddr(m[1] + m[2])
			if err != nil || addr.Is4() != (m[1] != "") {
				return nil, reject(400, "监听地址无效")
			}
		}
		host, _ := strconv.Atoi(m[3])
		inside, _ := strconv.Atoi(m[4])
		proto := m[5]
		if proto == "" {
			proto = "tcp"
		}
		p, err := network.ParsePort(strconv.Itoa(inside) + "/" + proto)
		if err != nil || inside == 0 || host == 0 || host > 65535 {
			return nil, reject(400, "端口号无效")
		}
		key := addr.String() + "/" + strconv.Itoa(host) + "/" + proto
		if used[key] {
			return nil, reject(400, "监听地址和端口重复")
		}
		used[key] = true
		bindings[p] = append(bindings[p], network.PortBinding{HostIP: addr, HostPort: strconv.Itoa(host)})
	}
	mounts := []mount.Mount{}
	destinations := map[string]bool{}
	for _, v := range items(o["volumes"]) {
		line, _ := v.(string)
		parts := strings.Split(line, ":")
		if len(line) > 512 || len(parts) < 2 || len(parts) > 3 || !imageVolumeName.MatchString(parts[0]) || (len(parts) == 3 && parts[2] != "ro" && parts[2] != "rw") {
			return nil, reject(400, "卷格式为 现有卷名:/容器目录[:ro 或 :rw]")
		}
		dir := parts[1]
		if dir == "/" || !path.IsAbs(dir) || path.Clean(dir) != dir || !validExportDir(dir) || destinations[dir] {
			return nil, reject(400, "挂载点必须是唯一的容器目录")
		}
		destinations[dir] = true
		mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: parts[0], Target: dir, ReadOnly: len(parts) == 3 && parts[2] == "ro", VolumeOptions: &mount.VolumeOptions{NoCopy: true}})
	}
	keys := map[string]bool{}
	for _, v := range items(o["env"]) {
		s, _ := v.(string)
		m := imageEnvInput.FindStringSubmatch(s)
		if m == nil || len(s) > 4096 || keys[m[1]] {
			return nil, reject(400, "请按 KEY=value 填写环境变量，键名须唯一")
		}
		keys[m[1]] = true
	}
	if q.api.Vault == nil {
		return nil, reject(503, "未配置凭据密钥")
	}
	vars := encode(o["env"])
	if len(vars) > 256<<10 {
		return nil, reject(400, "环境变量过长")
	}
	encrypted, err := q.api.Vault.SealBound("config-file:container-env:"+sel.server+":"+sel.id+":"+name, vars)
	if err != nil {
		return nil, err
	}
	return object{"name": name, "start": start, "bindings": bindings, "mounts": mounts, "env": encrypted}, nil
}
