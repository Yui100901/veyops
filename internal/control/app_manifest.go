package control

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
)

var appResourceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,125}$`)
var appImagePlatform = regexp.MustCompile(`^linux/[a-z0-9_]+(/[a-z0-9.]+)?$`)
var appPortKey = regexp.MustCompile(`^[1-9][0-9]{0,4}/(tcp|udp|sctp)$`)
var appConfigFields = []string{"Env", "Cmd", "Entrypoint", "WorkingDir", "User", "Labels", "ExposedPorts", "Healthcheck", "StopSignal", "StopTimeout", "Tty", "OpenStdin", "Domainname", "Hostname"}

func appBool(v any) bool    { _, ok := v.(bool); return ok }
func appPath(v string) bool { return validMountPath(v) && v != "/" && len(v) < 1024 }
func appLabels(k string) bool {
	return !strings.HasPrefix(k, "io.veyops.") && !strings.HasPrefix(k, "com.docker.")
}
func appManifestArchive(row object, name string) bool {
	if row["archive"] == nil {
		return true
	}
	a := obj(row["archive"])
	return field(a, "file") == name && inRange(a["bytes"], 1, appFileLimit, true) && planHash.MatchString(field(a, "sha256"))
}
func validateAppManifest(m object) error {
	if m["version"] != float64(1) || field(m, "engine") == "" || len(items(m["containers"])) == 0 {
		return errAppPackage
	}
	names := map[string]map[string]bool{}
	for k, limit := range map[string]int{"images": 20, "containers": 20, "networks": 64, "volumes": 64} {
		a := items(m[k])
		if a == nil || len(a) > limit {
			return errAppPackage
		}
		names[k] = map[string]bool{}
		for i, v := range a {
			r := obj(v)
			name := field(r, "name")
			if k == "images" {
				name = field(r, "id")
				if !dockerinventory.ImageID.MatchString(name) || !appImagePlatform.MatchString(field(r, "platform")) || !appManifestArchive(r, fmt.Sprintf("image-%d.tgz", i)) {
					return errAppPackage
				}
			} else if !appResourceName.MatchString(name) {
				return errAppPackage
			}
			if names[k][name] {
				return errAppPackage
			}
			names[k][name] = true
			switch k {
			case "volumes":
				if field(r, "driver") == "" || items(r["writers"]) == nil || (r["tree"] == nil) != (r["archive"] == nil) || !appManifestArchive(r, fmt.Sprintf("volume-%d.tar", i)) {
					return errAppPackage
				}
				if r["archive"] != nil && (r["driver"] != "local" || r["copyable"] != true || !planHash.MatchString(field(obj(r["tree"]), "digest"))) {
					return errAppPackage
				}
				for _, w := range items(r["writers"]) {
					if _, ok := w.(string); !ok {
						return errAppPackage
					}
				}
			case "networks":
				if name == "host" || !(r["driver"] == "bridge" || name == "none" && r["driver"] == "null") || !appBool(r["internal"]) {
					return errAppPackage
				}
			}
		}
	}
	for _, v := range items(m["containers"]) {
		c := obj(v)
		config := obj(c["config"])
		if !dockerinventory.ContainerID.MatchString(field(c, "id")) || !names["images"][field(c, "image")] || !appBool(c["running"]) || !appBool(c["readonlyRoot"]) || !known(config, appConfigFields...) {
			return errAppPackage
		}
		for _, val := range config {
			if val == nil {
				return errAppPackage
			}
		}
		if config["Labels"] != nil && obj(config["Labels"]) == nil {
			return errAppPackage
		}
		for k, val := range obj(config["Labels"]) {
			if _, ok := val.(string); !ok || !appLabels(k) {
				return errAppPackage
			}
		}
		if len(items(c["networks"])) == 0 || items(c["mounts"]) == nil || items(c["ports"]) == nil {
			return errAppPackage
		}
		for _, v := range items(c["networks"]) {
			r := obj(v)
			if !names["networks"][field(r, "name")] || items(r["aliases"]) == nil {
				return errAppPackage
			}
			for _, a := range items(r["aliases"]) {
				if name, ok := a.(string); !ok || !appResourceName.MatchString(name) {
					return errAppPackage
				}
			}
		}
		for _, v := range items(c["ports"]) {
			r := obj(v)
			host, err := strconv.ParseUint(field(r, "host"), 10, 16)
			if err != nil || host == 0 || len(field(r, "host")) > 5 || !appPortKey.MatchString(field(r, "port")) {
				return errAppPackage
			}
			port, _, _ := strings.Cut(field(r, "port"), "/")
			if _, err = strconv.ParseUint(port, 10, 16); err != nil {
				return errAppPackage
			}
			if ip, ok := r["ip"].(string); !ok || ip != "" && net.ParseIP(ip) == nil {
				return errAppPackage
			}
		}
		seen := map[string]bool{}
		for _, v := range items(c["mounts"]) {
			r := obj(v)
			t, s := field(r, "target"), field(r, "source")
			if !appPath(t) || seen[t] || !appBool(r["rw"]) {
				return errAppPackage
			}
			seen[t] = true
			switch r["kind"] {
			case "named", "anonymous":
				if !names["volumes"][s] {
					return errAppPackage
				}
			case "bind":
				if !appPath(s) {
					return errAppPackage
				}
			case "tmpfs":
				if r["source"] != "" {
					return errAppPackage
				}
			default:
				return errAppPackage
			}
		}
		r := obj(c["restart"])
		if _, ok := r["Name"].(string); !ok || !slices.Contains([]string{"", "no", "always", "unless-stopped", "on-failure"}, field(r, "Name")) || !inRange(r["MaximumRetryCount"], 0, 1<<31-1, true) {
			return errAppPackage
		}
	}
	return nil
}

// Never project the encrypted environment, entrypoint, labels or commands.
func appSummary(m object) object {
	out := selectFields(m, "engine", "created", "networks", "images", "volumes")
	var containers []object
	for _, v := range items(m["containers"]) {
		r := obj(v)
		c := selectFields(r, "id", "name", "image", "running", "ports", "mounts")
		networks := []string{}
		for _, n := range items(r["networks"]) {
			networks = append(networks, field(obj(n), "name"))
		}
		c["networks"] = networks
		containers = append(containers, c)
	}
	out["containers"] = containers
	return out
}

// Node validates compose.yaml against the byte-for-byte JSON.stringify
// projection, including property order and indentation.
func appComposeText(m object) string {
	type port struct {
		Target    int    `json:"target"`
		Published string `json:"published"`
		Protocol  string `json:"protocol"`
		IP        string `json:"host_ip,omitempty"`
	}
	type mount struct {
		Type     string `json:"type"`
		Target   string `json:"target"`
		Source   string `json:"source,omitempty"`
		ReadOnly bool   `json:"read_only"`
	}
	type service struct {
		Image   string  `json:"image"`
		Ports   []port  `json:"ports"`
		Volumes []mount `json:"volumes"`
	}
	var services, volumes []string
	for _, item := range items(m["containers"]) {
		c := obj(item)
		s := service{field(c, "image"), []port{}, []mount{}}
		for _, v := range items(c["ports"]) {
			p := obj(v)
			target, protocol, _ := strings.Cut(field(p, "port"), "/")
			n, _ := strconv.Atoi(target)
			s.Ports = append(s.Ports, port{n, field(p, "host"), protocol, field(p, "ip")})
		}
		for _, v := range items(c["mounts"]) {
			r := obj(v)
			t := mount{"volume", field(r, "target"), field(r, "source"), r["rw"] != true}
			switch r["kind"] {
			case "bind":
				t.Type, t.Source = "bind", "REQUIRES_TARGET_MAPPING"
			case "tmpfs":
				t.Type, t.Source = "tmpfs", ""
			}
			s.Volumes = append(s.Volumes, t)
		}
		services = append(services, jsJSON(c["name"])+":"+jsJSON(s))
	}
	for _, v := range items(m["volumes"]) {
		volumes = append(volumes, jsJSON(obj(v)["name"])+`:{"external":true}`)
	}
	var out bytes.Buffer
	raw := `{"services":{` + strings.Join(services, ",") + `},"volumes":{` + strings.Join(volumes, ",") + `}}`
	_ = json.Indent(&out, []byte(raw), "", "  ")
	return out.String()
}
