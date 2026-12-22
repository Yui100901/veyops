package graphadvance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/Yui100901/veyops/internal/buildreport"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/taskworker"
)

type commandSet struct {
	Caches            map[string]*depcache.Config       `json:",omitempty"`
	Reports           map[string]buildreport.Specs      `json:",omitempty"`
	Retries           map[string]*taskworker.GraphRetry `json:",omitempty"`
	EnvironmentDigest string                            `json:",omitempty"`
	History           *taskworker.GraphHistory          `json:",omitempty"`
	Checkouts         []taskworker.GraphCheckout        `json:",omitempty"`
	Steps             map[string][]taskworker.Step
	Target            taskworker.Target
	Workspace         taskworker.CanvasWorkspace
	Inputs            []taskworker.GraphInput           `json:",omitempty"`
	Outputs           []taskworker.GraphPath            `json:",omitempty"`
	Images            []taskworker.GraphImage           `json:",omitempty"`
	Builds            map[string]*taskworker.GraphBuild `json:",omitempty"`
}

// BindCommands extends the reviewed configuration with the normalized programs
// for this publication. An older run with no binding must never start dispatching
// commands just because a newer binary recognizes its node type.
func BindCommands(flow, snapshot object) error {
	cmds, err := programs(flow, snapshot)
	if err != nil {
		return err
	}
	if cmds != nil {
		obj(snapshot["simplified"])["commandDigest"] = cmds.digest()
	}
	return nil
}

func (c *commandSet) digest() string {
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func plainConfig(c object, keys ...string) bool {
	if c == nil {
		return false
	}
	for k := range c {
		ok := false
		for _, key := range keys {
			if k == key {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func programs(flow, snapshot object) (*commandSet, error) {
	set := &commandSet{Steps: map[string][]taskworker.Step{}}
	if err := bindCheckouts(flow, obj(snapshot["simplified"]), set); err != nil {
		return nil, err
	}
	for _, raw := range list(flow["nodes"]) {
		n := obj(raw)
		id := text(n["id"])
		var config object
		var dir string
		add := func(key, name, cmd string) {
			if strings.TrimSpace(cmd) != "" {
				set.Steps[id] = append(set.Steps[id], taskworker.Step{Key: key, Name: name, Command: cmd, Directory: dir, Timeout: int(seconds(config["timeout"], 86400))})
			}
		}
		switch n["type"] {
		case "SHELL", "CHECK":
			config = obj(n["shell"])
			if !plainConfig(config, "command", "timeout", "directory", "continueOnFailure", "retry", "reports") {
				return nil, ErrUnsupported
			}
			dir = text(config["directory"])
			add("script", text(n["name"]), text(config["command"]))
		case "BUILD":
			config = obj(n["build"])
			if !plainConfig(config, "installCommand", "buildCommand", "repoPath", "timeout", "dockerfilePath", "retry", "reports", "dependencyCache") {
				return nil, ErrUnsupported
			}
			dir = text(config["repoPath"])
			add("install", "安装依赖", text(config["installCommand"]))
			if config["dependencyCache"] != nil {
				c, ok := depcache.Decode(config["dependencyCache"])
				if !ok || len(set.Steps[id]) == 0 {
					return nil, ErrUnsupported
				}
				if set.Caches == nil {
					set.Caches = map[string]*depcache.Config{}
				}
				set.Caches[id] = &c
			}
			add("build", "构建", text(config["buildCommand"]))
			if config["dockerfilePath"] != nil {
				build := &taskworker.GraphBuild{NodeID: id, ContextPath: dir, Dockerfile: text(config["dockerfilePath"])}
				if build.ContextPath == "" {
					build.ContextPath = "."
				}
				if !build.Valid() {
					return nil, ErrUnsupported
				}
				if set.Builds == nil {
					set.Builds = make(map[string]*taskworker.GraphBuild)
				}
				set.Builds[id] = build
				add("docker-build", "构建 Docker 镜像", ":")
			}
		default:
			continue
		}
		if config["reports"] != nil {
			specs, ok := buildreport.Decode(config["reports"])
			if !ok || config["continueOnFailure"] == true || n["type"] == "BUILD" && (strings.TrimSpace(text(config["buildCommand"])) == "" || !specs.Under(dir)) {
				return nil, ErrUnsupported
			}
			if set.Reports == nil {
				set.Reports = map[string]buildreport.Specs{}
			}
			set.Reports[id] = specs
		}
		if config["retry"] != nil {
			var retry taskworker.GraphRetry
			data, err := json.Marshal(config["retry"])
			if err != nil || json.Unmarshal(data, &retry) != nil || !retry.Valid() || n["type"] != "CHECK" && n["type"] != "BUILD" ||
				config["continueOnFailure"] == true || n["type"] == "BUILD" && (config["dockerfilePath"] != nil || strings.TrimSpace(text(config["buildCommand"])) == "") {
				return nil, ErrUnsupported
			}
			if set.Retries == nil {
				set.Retries = map[string]*taskworker.GraphRetry{}
			}
			set.Retries[id] = &retry
		}
		if len(set.Steps[id]) == 0 || config["timeout"] != nil && seconds(config["timeout"], 86400) == 0 || !empty(n["outputs"]) || !empty(n["inputs"]) {
			return nil, ErrUnsupported
		}
	}
	if len(set.Steps) == 0 {
		if set.History != nil {
			return nil, ErrUnsupported
		}
		return nil, nil
	}
	s := obj(snapshot["simplified"])
	pl := obj(s["placement"])
	env := obj(s["environment"])
	if flow["model"] != "FLOW_V2" || pl["location"] != "TARGET" || !empty(snapshot["credentials"]) {
		return nil, ErrUnsupported
	}
	if !empty(env["secretVariables"]) || !empty(env["fileBindings"]) {
		var credentials taskworker.GraphSecrets
		raw, err := json.Marshal(env)
		if err != nil || json.Unmarshal(raw, &credentials) != nil {
			return nil, ErrUnsupported
		}
		set.EnvironmentDigest = credentials.Digest()
		if set.EnvironmentDigest == "" || !credentials.MatchSources(set.Checkouts, set.History, obj(env["variables"])) {
			return nil, ErrUnsupported
		}
		for key := range credentials.IDs {
			if _, ok := obj(env["variables"])[key]; ok {
				return nil, ErrUnsupported
			}
		}
	}
	raw, err := json.Marshal(pl["target"])
	if err != nil || json.Unmarshal(raw, &set.Target) != nil {
		return nil, ErrUnsupported
	}
	t := set.Target
	if set.History != nil && !set.History.Valid(t) {
		return nil, ErrUnsupported
	}
	if t.ID == "" || t.Username == "" || t.Host == "" || t.Port < 1 || t.Port > 65535 || t.CredentialID == "" || t.CredentialNonce == "" || t.HostKeyFingerprint == "" {
		return nil, ErrUnsupported
	}
	w := taskworker.CanvasWorkspace{Root: text(pl["root"]), Slug: text(pl["projectSlug"]), Retention: text(obj(s["finish"])["workspaceRetention"]), Variables: map[string]string{}}
	w.ServiceID = text(s["serviceId"])
	for key, value := range obj(env["variables"]) {
		v, ok := value.(string)
		if !ok {
			return nil, ErrUnsupported
		}
		w.Variables[key] = v
	}
	var steps []taskworker.Step
	for _, list := range set.Steps {
		steps = append(steps, list...)
	}
	if w.Validate(steps) != nil {
		return nil, ErrUnsupported
	}
	if err := set.bindPaths(flow, s); err != nil {
		return nil, err
	}
	if len(set.Images)+len(set.Builds) > 0 && !taskworker.GraphImageSocket(t.DockerSocketPath) {
		return nil, ErrUnsupported
	}
	set.Workspace = w
	return set, nil
}
