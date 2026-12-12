package control

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/apptransfer"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type restoreJournal func(kind, name, status, detail string) error

func (q *request) restoreAppTransfer(ctx context.Context, c *client.Client, row object, dir string, verify func() error) error {
	input, err := parseObject(row["request_json"])
	if err != nil || input["kind"] != "RESTORE" || input["packageId"] != row["package_id"] || uuid.Validate(field(row, "id")) != nil {
		return errAppPackage
	}
	prior := field(input, "retryOf")
	if prior != "" {
		previous, err := q.failedAppRestore(prior, field(row, "actor_id"))
		if err != nil {
			return err
		}
		for _, k := range []string{"package_id", "engine_id", "server_id", "endpoint"} {
			if previous[k] != row[k] {
				return errAppPackage
			}
		}
		original, err := parseObject(previous["request_json"])
		if err != nil || jsJSON(original["options"]) != jsJSON(input["options"]) {
			return errAppPackage
		}
	}
	options := obj(input["options"])
	opts, err := readRestoreOptions(options)
	if err != nil {
		return err
	}
	manifest, err := q.openAppPackage(ctx, field(row, "package_id"), dir)
	if err != nil {
		return err
	}
	if err = verify(); err != nil {
		return err
	}
	plan, err := planAppRestore(ctx, c, manifest, options, opts, field(row, "id"), field(row, "engine_id"), prior)
	if err != nil {
		return err
	}
	if len(plan.blocks) != 0 || plan.preview["fingerprint"] != row["fingerprint"] {
		return reject(409, "目标状态已变化，请重新预检")
	}
	journal := func(k, n, s, d string) error {
		if err := verify(); err != nil {
			return err
		}
		return q.appJournal(row, k, n, s, d)
	}
	return plan.run(ctx, c, dir, verify, journal)
}

// Only send a single Docker-save entry with no tags. OCI and legacy tag
// indexes from the source must not be able to overwrite target references.
var restoreImageMember = regexp.MustCompile(`^(?:blobs/sha256/[0-9a-f]{64}|[0-9a-f]{64}(?:\.json|/(?:VERSION|json|layer\.tar)))$`)

func writeRestoreImage(ctx context.Context, in io.Reader, out io.Writer) error {
	z, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(appReader{ctx, z})
	tw := tar.NewWriter(out)
	seen := false
	var expanded int64
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		expanded += h.Size
		if expanded > 2*appFileLimit || i >= 20000 {
			return errAppPackage
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		var src io.Reader = tr
		size := h.Size
		if name == "manifest.json" {
			if seen || size > 4<<20 {
				return errAppPackage
			}
			var rows []struct {
				Config string
				Layers []string
			}
			raw, err := io.ReadAll(tr)
			if err != nil || json.Unmarshal(raw, &rows) != nil || len(rows) != 1 || !restoreImageMember.MatchString(rows[0].Config) {
				return errAppPackage
			}
			for _, layer := range rows[0].Layers {
				if !restoreImageMember.MatchString(layer) {
					return errAppPackage
				}
			}
			normalized := encode([]object{{"Config": rows[0].Config, "Layers": rows[0].Layers, "RepoTags": []string{}}})
			src = strings.NewReader(normalized)
			size = int64(len(normalized))
			seen = true
		} else if !restoreImageMember.MatchString(name) {
			continue
		}
		if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err = io.CopyN(tw, src, size); err != nil {
			return err
		}
	}
	if !seen {
		return errAppPackage
	}
	return tw.Close()
}
func loadRestoreImage(ctx context.Context, c *client.Client, dir string, im importImage) error {
	f, err := os.Open(filepath.Join(dir, im.Archive.File))
	if err != nil {
		return err
	}
	defer f.Close()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeRestoreImage(ctx, f, pw)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	_, err = (images.Engine{Client: c}).Load(ctx, pr, nil)
	_ = pr.Close()
	if rewrite := <-done; rewrite != nil {
		return rewrite
	}
	if rejectedImageStream(err, "load") {
		return errAppPackage
	}
	// The caller inspects the immutable image ID and platform even if the
	// transport closed after the entire request was accepted.
	return nil
}

func (p *appRestorePlan) run(ctx context.Context, c *client.Client, dir string, verify func() error, journal restoreJournal) error {
	for _, im := range p.manifest.Images {
		live, err := inspectOptional(ctx, c, im.ID)
		if err != nil {
			return err
		}
		if live.ID == "" {
			if im.Archive.File == "" {
				return errAppPackage
			}
			if err = journal("image", im.ID, "UNKNOWN", ""); err != nil {
				return err
			}
			if err = verify(); err != nil {
				return err
			}
			if err = loadRestoreImage(ctx, c, dir, im); err != nil {
				return err
			}
			live, err = c.ImageInspect(ctx, im.ID)
			if err != nil {
				return err
			}
		}
		if !restoreImageMatches(live, im) {
			return reject(409, "镜像恢复校验失败")
		}
		if err = journal("image", im.ID, "VERIFIED", ""); err != nil {
			return err
		}
	}
	for _, n := range p.manifest.Networks {
		dest := p.opts.network(n.Name)
		if err := p.checkNetwork(ctx, c, n); err != nil {
			return err
		}
		if p.networks[dest] == "" {
			if err := journal("network", n.Name, "UNKNOWN", dest); err != nil {
				return err
			}
			if err := verify(); err != nil {
				return err
			}
			result, err := c.NetworkCreate(ctx, dest, client.NetworkCreateOptions{Driver: "bridge", Internal: n.Internal, Labels: map[string]string{transferOwnerLabel: p.owner}})
			if err != nil || !dockerinventory.ContainerID.MatchString(result.ID) {
				return uncertainImage("目标网络创建结果待核实")
			}
			live, err := c.NetworkInspect(ctx, result.ID, client.NetworkInspectOptions{})
			if err != nil || live.Network.ID != result.ID || live.Network.Labels[transferOwnerLabel] != p.owner || live.Network.Name != dest || !restoreNetworkMatches(live.Network.Network, n) {
				return reject(409, "目标网络归属或配置已变化")
			}
			p.networks[dest] = result.ID
		}
		if err := journal("network", n.Name, "READY", dest+" · "+p.networks[dest]); err != nil {
			return err
		}
	}
	for _, v := range p.manifest.Volumes {
		if err := p.prepareVolume(ctx, c, dir, v, verify, journal); err != nil {
			return err
		}
	}
	return p.createContainers(ctx, c, verify, journal)
}
func (p *appRestorePlan) checkNetwork(ctx context.Context, c *client.Client, n restoreNetwork) error {
	list, err := c.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return err
	}
	dest := p.opts.network(n.Name)
	id := ""
	for _, live := range list.Items {
		if live.Name == dest {
			if id != "" || !restoreNetworkMatches(live.Network, n) {
				return reject(409, "目标网络不唯一或配置已变化")
			}
			id = live.ID
		}
	}
	if id != p.networks[dest] {
		return reject(409, "目标网络已变化")
	}
	return nil
}
func (p *appRestorePlan) checkVolume(ctx context.Context, c *client.Client, name string) error {
	live, err := c.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if err != nil || restoreVolumeIdentity(live.Volume) != p.volumes[name] {
		return reject(409, "目标卷身份已变化")
	}
	return nil
}
func (p *appRestorePlan) prepareVolume(ctx context.Context, c *client.Client, dir string, v restoreVolume, verify func() error, journal restoreJournal) error {
	dest := p.volumeNames[v.Name]
	if p.opts.VolumeMap[v.Name] != "" {
		if err := p.checkVolume(ctx, c, dest); err != nil {
			return err
		}
		return journal("volume", v.Name, "EXTERNAL", dest)
	}
	if err := journal("volume", v.Name, "UNKNOWN", dest); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	result, err := c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: dest, Driver: "local", Labels: map[string]string{transferOwnerLabel: p.owner}})
	live := result.Volume
	if err != nil || live.Name != dest || live.Driver != "local" || live.Scope != "local" || len(live.Options) != 0 || live.Labels[transferOwnerLabel] != p.owner {
		return uncertainImage("候选卷归属或驱动待核实")
	}
	p.volumes[dest] = restoreVolumeIdentity(live)
	if v.Archive == nil {
		return journal("volume", v.Name, "CONFIG_ONLY", dest)
	}
	if err = journal("volume", v.Name, "COPYING", dest); err != nil {
		return err
	}
	err = appVolumeHelper(ctx, c, p.owner, dest, p.manifest.Images[0].ID, true, verify, func(id, path string) error {
		guard := func() error {
			if err := verify(); err != nil {
				return err
			}
			return p.checkVolume(ctx, c, dest)
		}
		file, err := filepath.Abs(filepath.Join(dir, v.Archive.File))
		if err != nil {
			return err
		}
		unknown, err := apptransfer.RestorePinned(ctx, c, field(p.preview, "engine"), p.owner, dest, id, path, file, v.Archive.SHA256, v.Archive.Bytes, guard)
		if err != nil && !unknown {
			return err
		}
		if err = guard(); err != nil {
			return err
		}
		result, err := c.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: path + "/."})
		if err != nil {
			return err
		}
		defer result.Content.Close()
		tree, err := appVolumeTree(ctx, result.Content)
		if err != nil || jsJSON(tree) != jsJSON(v.Tree) {
			return reject(409, "目标卷的文件内容、目录、属主或权限校验失败")
		}
		return nil
	})
	if err != nil {
		return errors.Join(err, journal("volume", v.Name, "UNKNOWN", dest))
	}
	state := "VERIFIED"
	if v.Tree["files"] == float64(0) && v.Tree["directories"] == float64(0) {
		state = "EMPTY"
	}
	return journal("volume", v.Name, state, dest+" · "+field(v.Tree, "digest"))
}
func (p *appRestorePlan) containerOptions(source restoreContainer) (client.ContainerCreateOptions, error) {
	cfg := source.Config
	cfg.Image = source.Image
	cfg.Labels = maps.Clone(cfg.Labels)
	if cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}
	cfg.Labels[transferOwnerLabel] = p.owner
	h := &container.HostConfig{NetworkMode: container.NetworkMode(p.opts.network(source.Networks[0].Name)), RestartPolicy: source.Restart, ReadonlyRootfs: source.ReadonlyRoot, PortBindings: network.PortMap{}}
	for _, port := range source.Ports {
		b := p.opts.port(source.Name, port)
		key, err := network.ParsePort(b.Port)
		if err != nil {
			return client.ContainerCreateOptions{}, errAppPackage
		}
		ip, _ := netip.ParseAddr(b.IP)
		h.PortBindings[key] = append(h.PortBindings[key], network.PortBinding{HostIP: ip, HostPort: b.Host})
	}
	for _, v := range source.Mounts {
		m := mount.Mount{Target: v.Target, ReadOnly: !v.RW}
		switch v.Kind {
		case "tmpfs":
			m.Type = mount.TypeTmpfs
		case "bind":
			m.Type = mount.TypeBind
			m.Source = p.opts.BindMap[v.Source]
		case "named", "anonymous":
			m.Type = mount.TypeVolume
			m.Source = p.volumeNames[v.Source]
			m.VolumeOptions = &mount.VolumeOptions{NoCopy: true}
		default:
			return client.ContainerCreateOptions{}, errAppPackage
		}
		if m.Type != mount.TypeTmpfs && m.Source == "" {
			return client.ContainerCreateOptions{}, errAppPackage
		}
		h.Mounts = append(h.Mounts, m)
	}
	nc := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{}}
	for _, n := range source.Networks {
		dest := p.opts.network(n.Name)
		endpoint := &network.EndpointSettings{NetworkID: p.networks[dest]}
		if endpoint.NetworkID == "" {
			return client.ContainerCreateOptions{}, errAppPackage
		}
		if n.Name != "none" && n.Name != "bridge" {
			endpoint.Aliases = n.Aliases
		}
		nc.EndpointsConfig[dest] = endpoint
	}
	return client.ContainerCreateOptions{Name: p.opts.name(source.Name), Config: &cfg, HostConfig: h, NetworkingConfig: nc}, nil
}
func (p *appRestorePlan) createContainers(ctx context.Context, c *client.Client, verify func() error, journal restoreJournal) error {
	type candidate struct{ id, name, image string }
	var start []candidate
	inspect := func(v candidate) (*container.State, error) {
		if err := verify(); err != nil {
			return nil, err
		}
		result, err := c.ContainerInspect(ctx, v.id, client.ContainerInspectOptions{})
		live := result.Container
		if err != nil || live.State == nil || live.ID != v.id || live.Image != v.image || live.Config == nil || live.Config.Labels[transferOwnerLabel] != p.owner {
			return nil, reject(409, "候选容器身份已变化")
		}
		return live.State, nil
	}

	for _, source := range p.manifest.Containers {
		for _, n := range p.manifest.Networks {
			if err := p.checkNetwork(ctx, c, n); err != nil {
				return err
			}
		}
		list, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
		if err != nil {
			return err
		}
		binds := restoreBindChoices(list.Items)
		for _, v := range source.Mounts {
			if v.Kind == "bind" {
				writable, ok := binds[p.opts.BindMap[v.Source]]
				if !ok || v.RW && !writable {
					return reject(409, "目标 bind 已变化")
				}
			}
			if v.Kind == "named" || v.Kind == "anonymous" {
				if err = p.checkVolume(ctx, c, p.volumeNames[v.Source]); err != nil {
					return err
				}
			}
		}
		if len(source.Ports) > 0 {
			ports, err := restorePublished(ctx, c, list.Items)
			if err != nil {
				return err
			}
			for _, b := range source.Ports {
				for _, live := range ports {
					if live.overlaps(p.opts.port(source.Name, b)) {
						return reject(409, "目标端口已被占用")
					}
				}
			}
		}
		opts, err := p.containerOptions(source)
		if err != nil {
			return err
		}
		if err = journal("container", opts.Name, "UNKNOWN", ""); err != nil {
			return err
		}
		if err = verify(); err != nil {
			return err
		}
		created, err := c.ContainerCreate(ctx, opts)
		if err != nil || !dockerinventory.ContainerID.MatchString(created.ID) {
			return uncertainImage("容器创建结果待核实")
		}
		v := candidate{created.ID, opts.Name, source.Image}
		state, err := inspect(v)
		if err != nil {
			return err
		}
		if state.Status != "created" || state.Running {
			return reject(409, "候选容器未保持待启动状态")
		}
		if source.Running && p.opts.Start {
			start = append(start, v)
		}
		if err = journal("container", v.name, "CREATED", v.id); err != nil {
			return err
		}
	}
	for _, v := range start {
		state, err := inspect(v)
		if err != nil {
			return err
		}
		if state.Status != "created" {
			return reject(409, "候选容器不在待启动状态")
		}
		if _, err = c.ContainerStart(ctx, v.id, client.ContainerStartOptions{}); err != nil {
			return uncertainImage("容器启动结果待核实")
		}
	}
	for _, v := range start {
		deadline := time.Now().Add(time.Minute)
		for {
			state, err := inspect(v)
			if err != nil {
				return err
			}
			if !state.Running || state.Status != "running" {
				return reject(409, "候选容器未在运行")
			}
			if state.Health == nil || state.Health.Status == "healthy" {
				break
			}
			if state.Health.Status == "unhealthy" || time.Now().After(deadline) {
				return reject(409, "候选容器健康检查失败")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		if err := journal("container", v.name, "RUNNING", v.id); err != nil {
			return err
		}
	}
	return nil
}
