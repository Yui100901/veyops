package control

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/transport"
	"io"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/moby/moby/client"
)

//go:embed package_paths.py
var packagePathsScript string

type packageTargetName struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type packageNameCheck struct {
	packageTargetName
	Present   bool   `json:"present"`
	PathState string `json:"pathState,omitempty"`
}

func packageTargetNames(b object) ([]packageTargetName, error) {
	rows, ok := b["resources"].([]any)
	if !ok || len(rows) == 0 || len(rows) > 256 {
		return nil, reject(400, "请选择 1 至 256 项目标资源")
	}
	names := make([]packageTargetName, 0, len(rows))
	seen := map[packageTargetName]bool{}
	for _, row := range rows {
		r := obj(row)
		target := packageTargetName{Kind: field(r, "kind"), Name: field(r, "name")}
		if len(r) != 2 || seen[target] {
			return nil, reject(400, "目标资源重复或无效")
		}
		switch target.Kind {
		case "container":
			if len(target.Name) < 2 || !newContainerName.MatchString(target.Name) {
				return nil, reject(400, "目标容器名称无效")
			}
		case "port":
			if _, ok := parsePublishedPort(target.Name); !ok {
				return nil, reject(400, "无效的目标发布端口")
			}
		case "bind":
			if !validMountPath(target.Name) || target.Name == "/" {
				return nil, reject(400, "请输入规范的非根绝对挂载路径")
			}
		case "network":
			if !imageVolumeName.MatchString(target.Name) {
				return nil, reject(400, "目标网络名称无效")
			}
		case "volume":
			if len(target.Name) < 2 || !imageVolumeName.MatchString(target.Name) {
				return nil, reject(400, "目标卷名称无效")
			}
		default:
			return nil, reject(400, "目标资源类型无效")
		}
		seen[target] = true
		names = append(names, target)
	}
	return names, nil
}

// Compare exact names, including stopped containers. Inspect-by-name is
// ambiguous when one container's name also resolves to another container's ID.
func inspectPackageNames(ctx context.Context, c *client.Client, names []packageTargetName, probe func([]string) ([]string, error)) (object, error) {
	before, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || before.Info.ID == "" {
		return nil, errors.New("cannot identify target engine")
	}
	present := make(map[packageTargetName]bool, len(names))
	paths := map[packageTargetName]string{}
	wanted := map[packageTargetName]bool{}
	volumeVersions := map[packageTargetName]string{}
	states := map[packageTargetName]string{}
	var containers, volumes, networks bool
	ports := map[packageTargetName]publishedPort{}
	for _, name := range names {
		wanted[name] = true
		if name.Kind == "bind" {
			paths[name] = name.Name
			states[name] = "UNKNOWN"
		}
		containers = containers || name.Kind == "container"
		volumes = volumes || name.Kind == "volume"
		networks = networks || name.Kind == "network"
		if name.Kind == "port" {
			ports[name], _ = parsePublishedPort(name.Name)
		}
	}
	if containers || len(ports) > 0 {
		list, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
		if err != nil {
			return nil, err
		}
		for _, c := range list.Items {
			for _, binding := range c.Ports {
				for name, port := range ports {
					if port.overlaps(binding) {
						present[name] = true
					}
				}
			}
			for _, name := range c.Names {
				present[packageTargetName{"container", strings.TrimPrefix(name, "/")}] = true
			}
		}
	}
	if networks {
		list, err := c.NetworkList(ctx, client.NetworkListOptions{})
		if err != nil {
			return nil, err
		}
		for _, n := range list.Items {
			present[packageTargetName{"network", n.Name}] = true
		}
	}
	if volumes {
		list, err := c.VolumeList(ctx, client.VolumeListOptions{})
		if err != nil {
			return nil, err
		}
		if len(list.Warnings) > 0 {
			return nil, errors.New("incomplete target volume inventory")
		}
		for _, vol := range list.Items {
			key := packageTargetName{"volume", vol.Name}
			if !wanted[key] {
				continue
			}
			present[key] = true
			states[key] = "UNKNOWN"
			root := before.Info.DockerRootDir
			if vol.Driver == "local" && vol.Scope == "local" && len(vol.Options) == 0 && vol.CreatedAt != "" && validMountPath(root) && root != "/" && vol.Mountpoint == path.Join(root, "volumes", vol.Name, "_data") {
				paths[key] = vol.Mountpoint
				volumeVersions[key] = vol.CreatedAt
			}
		}
	}
	if len(paths) > 0 && probe != nil {
		var ordered []packageTargetName
		var input []string
		for _, n := range names {
			if path, ok := paths[n]; ok {
				ordered = append(ordered, n)
				input = append(input, path)
			}
		}
		values, e := probe(input)
		if e == nil && len(values) == len(ordered) {
			for i, n := range ordered {
				v := values[i]
				if !slices.Contains([]string{"MISSING", "UNSAFE", "FILE", "EMPTY", "NONEMPTY"}, v) {
					continue
				}
				if n.Kind == "volume" {
					if v != "EMPTY" && v != "NONEMPTY" {
						continue
					}
					detail, e := c.VolumeInspect(ctx, n.Name, client.VolumeInspectOptions{})
					if e != nil || detail.Volume.CreatedAt != volumeVersions[n] || detail.Volume.Mountpoint != paths[n] || detail.Volume.Driver != "local" || len(detail.Volume.Options) != 0 {
						continue
					}
				} else {
					present[n] = v != "MISSING"
				}
				states[n] = v
			}
		}
	}
	after, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || after.Info.ID != before.Info.ID {
		return nil, errors.New("target engine identity changed")
	}
	checks := make([]packageNameCheck, 0, len(names))
	for _, name := range names {
		checks = append(checks, packageNameCheck{name, present[name], states[name]})
	}
	return object{"engineId": before.Info.ID, "observedAt": now(), "resources": checks}, nil
}

func (q *request) checkPackageTargets() (any, error) {
	b, err := q.body("resources")
	if err != nil {
		return nil, err
	}
	names, err := packageTargetNames(b)
	if err != nil {
		return nil, err
	}
	t, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
	defer cancel()
	var result object
	release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return nil, err
	}
	defer release()
	err = q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
		c, err := dockerendpoint.Open(t.Socket, ssh.DialContext)
		if err != nil {
			return err
		}
		defer c.Close()
		result, err = inspectPackageNames(ctx, c, names, func(paths []string) ([]string, error) {
			session, e := ssh.NewSession()
			if e != nil {
				return nil, e
			}
			defer session.Close()
			var out probeOutput
			session.Stdin = strings.NewReader(encode(paths))
			session.Stdout = &out
			session.Stderr = io.Discard
			if e = session.Run("python3 -I -S -c " + shellArgument(packagePathsScript)); e != nil {
				return nil, e
			}
			var values []string
			e = json.Unmarshal([]byte(out.String()), &values)
			return values, e
		})
		return err
	})
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return nil, p
		}
		return nil, reject(502, "无法完整核对目标资源，请检查 SSH 连接、Docker 服务及访问权限")
	}
	return result, q.verifyDocker(t)
}
