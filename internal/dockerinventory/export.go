package dockerinventory

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/diff"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/Yui100901/docker-manager/sdk/sensitive"
	"github.com/moby/moby/api/types/container"
	"go.yaml.in/yaml/v3"
)

const hidden = "<需补填>"

func mask(s string) string {
	if s != "" {
		return hidden
	}
	return ""
}
func maskMap(m map[string]string) map[string]string {
	out := maps.Clone(m)
	for k, v := range out {
		out[k] = mask(v)
	}
	return out
}
func maskArgs(args []string) []string {
	out := slices.Clone(args)
	for i := range out {
		out[i] = mask(out[i])
	}
	return out
}

// The platform hides arbitrary user values even when their key does not look secret.
// Perform both SDK transforms on the same sanitized inspection.
func sanitize(v container.InspectResponse) container.InspectResponse {
	cfg := *v.Config
	host := *v.HostConfig
	cfg.Env = slices.Clone(cfg.Env)
	for i, s := range cfg.Env {
		k, val, ok := strings.Cut(s, "=")
		if ok {
			cfg.Env[i] = k + "=" + mask(val)
		}
	}
	cfg.Labels = maskMap(cfg.Labels)
	cfg.Cmd = maskArgs(cfg.Cmd)
	cfg.Entrypoint = maskArgs(cfg.Entrypoint)
	if cfg.Healthcheck != nil {
		h := *cfg.Healthcheck
		h.Test = maskArgs(h.Test)
		cfg.Healthcheck = &h
	}
	host.LogConfig.Config = maskMap(host.LogConfig.Config)
	host.Sysctls = maskMap(host.Sysctls)
	host.Tmpfs = maskMap(host.Tmpfs)
	v.Config = &cfg
	v.HostConfig = &host
	return v
}

type Export struct {
	// Validate a service binding against this exact inspection without exposing its raw labels.
	Source Instance       `json:"-"`
	ID     string         `json:"id"`
	Config map[string]any `json:"config"`
}
type Problem struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}
type Report struct {
	Configs    []Export  `json:"configs"`
	Errors     []Problem `json:"errors"`
	Run        string    `json:"run"`
	Compose    string    `json:"compose"`
	Notes      []string  `json:"notes"`
	ObservedAt int64     `json:"observedAt"`
}

func render(ctx context.Context, v container.InspectResponse) (runconfig.ParsedResult, map[string]any, error) {
	v = sanitize(v)
	parsed, e := runconfig.Normalize(ctx, v, runconfig.Options{PreserveVolumes: true, RedactProfile: string(sensitive.ProfileStrict)})
	if e != nil {
		return parsed, nil, e
	}
	// Compare from a common baseline so the same fields can be compared across isolated hosts.
	d, e := diff.Compare("baseline", v.ID, container.InspectResponse{}, v, diff.Options{RedactProfile: sensitive.ProfileStrict})
	if e != nil {
		return parsed, nil, e
	}
	fields := map[string]any{"name": parsed.Name, "imageId": v.Image}
	for _, f := range append(d.Added, d.Changed...) {
		var val any
		if json.Unmarshal([]byte(f.Right), &val) != nil {
			val = f.Right
		}
		fields[f.Path] = val
	}
	if !ImageID.MatchString(v.Image) || parsed.ImageArgIndex < 0 || parsed.ImageArgIndex >= len(parsed.Command) {
		return parsed, nil, errors.New("missing image identity")
	}
	parsed.Compose.Image = v.Image
	parsed.Command[parsed.ImageArgIndex] = v.Image
	return parsed, fields, nil
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// The SDK supplies paths for named volumes, but drops read-only flags on
// those volumes and the retry count in the Compose restart directive.
func preserveMountsAndRestart(p *runconfig.ParsedResult, v container.InspectResponse) {
	policy := v.HostConfig.RestartPolicy
	if policy.Name == "on-failure" && policy.MaximumRetryCount > 0 {
		p.Compose.Restart = "on-failure:" + strconv.Itoa(policy.MaximumRetryCount)
	}
	for _, m := range v.Mounts {
		if m.RW || (m.Type != "volume" && m.Type != "bind") {
			continue
		}
		src := m.Source
		if m.Type == "volume" {
			src = m.Name
		}
		if src == "" {
			continue
		}
		prefix := src + ":" + m.Destination
		for i, volume := range p.Compose.Volumes {
			if volume != prefix && !strings.HasPrefix(volume, prefix+":") {
				continue
			}
			flags := strings.Split(strings.TrimPrefix(strings.TrimPrefix(volume, prefix), ":"), ",")
			if slices.Contains(flags, "ro") {
				continue
			}
			flags = slices.DeleteFunc(flags, func(flag string) bool { return flag == "" || flag == "rw" })
			updated := prefix + ":" + strings.Join(append(flags, "ro"), ",")
			p.Compose.Volumes[i] = updated
			for j := 1; j < p.ImageArgIndex; j++ {
				if p.Command[j-1] == "-v" && p.Command[j] == volume {
					p.Command[j] = updated
				}
			}
		}
	}
}

func (r *Reader) Export(ctx context.Context, ids []string) (Report, error) {
	report := Report{Configs: []Export{}, Errors: []Problem{}, Notes: []string{"入口、命令参数、环境和标签值已脱敏，复用前需补填。卷与网络需要在目标服务器准备。"}, ObservedAt: time.Now().UnixMilli()}
	compose := runconfig.ComposeFile{Services: map[string]runconfig.ComposeService{}, Volumes: map[string]any{}, Networks: map[string]any{}}
	var commands []string
	for _, id := range ids {
		v, e := r.inspect(ctx, id)
		if e == nil {
			p, c, err := render(ctx, v)
			e = err
			if e == nil {
				preserveMountsAndRestart(&p, v)
				source := Instance{ID: id, Type: "DOCKER", Name: strings.TrimPrefix(v.Name, "/"), Project: v.Config.Labels["com.docker.compose.project"], Service: v.Config.Labels["com.docker.compose.service"], Runtime: v.Config.Labels["io.veyops.service"]}
				report.Configs = append(report.Configs, Export{ID: id, Config: c, Source: source})
				compose.Services[p.Name] = p.Compose
				for _, name := range p.NamedVolumes {
					compose.Volumes[name] = map[string]bool{"external": true}
				}
				for _, name := range p.Networks {
					compose.Networks[name] = map[string]bool{"external": true}
				}
				for i, arg := range p.Command {
					if (i == 0 && arg == "docker") || (i == 1 && arg == "run") {
						continue
					}
					p.Command[i] = quote(arg)
				}
				commands = append(commands, strings.Join(p.Command, " "))
				report.Notes = append(report.Notes, p.Warnings...)
			}
		}
		if e != nil {
			report.Errors = append(report.Errors, Problem{id, "无法读取配置，容器可能已删除或不可访问"})
		}
	}
	bytes, e := yaml.Marshal(compose)
	// Compose interpolates values even in a generated YAML file.
	report.Compose = strings.ReplaceAll(string(bytes), "$", "$$")
	report.Run = strings.Join(commands, "\n\n")
	return report, e
}
