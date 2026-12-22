// Package modules describes product boundaries. The old migration switches
// identify implementations only and never grant access to a product feature.
package modules

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type Definition struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Requires []string `json:"requires"`
	Optional []string `json:"optional"`
	Provides []string `json:"provides"`
}

// Dependencies consume the named module's exported capabilities. Optional
// dependencies only add capabilities when selected, never enable the provider.
func Definitions() []Definition {
	var all []Definition
	add := func(id, label, required, optional, provides string) {
		all = append(all, Definition{id, label, strings.Fields(required), strings.Fields(optional), strings.Fields(provides)})
	}
	add("core", "基础平台", "", "", "health settings queue audit history backup")
	add("access", "账号与权限", "core", "", "session authorize")
	add("credentials", "凭据", "access", "", "vault")
	add("resources", "资源目录", "access", "nodes projects delivery containers monitor", "resolve search")
	add("nodes", "节点与分组", "resources", "", "nodes groups capabilities")
	add("servers", "服务器接入", "nodes credentials", "", "ssh")
	add("https", "HTTPS 网关", "nodes credentials", "", "https.ingress https.dispatch")
	add("wss", "设备 WSS", "nodes credentials", "actions telemetry events", "wss.ingress wss.dispatch")
	add("mqtt", "MQTT 接入", "nodes credentials", "actions telemetry events", "mqtt.ingress mqtt.dispatch")
	add("telemetry", "属性与数据", "nodes", "https mqtt wss events projects", "report history.read")
	add("events", "事件", "resources", "nodes mqtt wss https monitor projects flows delivery notifications", "event.publish event.consume")
	add("actions", "节点控制", "nodes", "https mqtt wss servers", "preview dispatch receipt")
	add("operations", "服务器运维", "servers", "actions notifications", "command operation.schedule files")
	add("projects", "项目", "resources", "nodes", "project")
	add("flows", "执行链", "projects", "delivery operations actions events telemetry logs notifications", "compile run trigger decision")
	add("containers", "容器与镜像", "servers", "", "inventory image")
	add("delivery", "构建与发布", "flows servers", "containers", "git build release approve rollback")
	add("monitor", "服务监控", "servers", "notifications projects delivery logs operations containers", "sample alert maintenance")
	add("logs", "日志", "resources", "monitor nodes https mqtt wss events telemetry", "logs.read logs.collect")
	add("notifications", "通知", "access", "credentials", "inbox mail")
	add("ai", "AI 助手", "credentials", "operations flows delivery containers", "agent")
	return all
}

type Entry struct{ Kind, Owner, Name string }

//go:embed entries.txt
var registry string

func Entries() []Entry {
	var result []Entry
	for i, line := range strings.Split(registry, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) < 3 {
			panic(fmt.Sprintf("modules/entries.txt:%d: invalid binding", i+1))
		}
		for _, n := range f[2:] {
			result = append(result, Entry{f[0], f[1], n})
		}
	}
	return result
}

func Validate(defs []Definition, entries []Entry) error {
	index := map[string]Definition{}
	for _, d := range defs {
		if d.ID == "" || len(d.Provides) == 0 || index[d.ID].ID != "" {
			return fmt.Errorf("module %q has no capabilities or is duplicated", d.ID)
		}
		index[d.ID] = d
	}
	visited := map[string]bool{}
	var visit func(string, []string) error
	visit = func(id string, path []string) error {
		if visited[id] {
			return nil
		}
		d, ok := index[id]
		if !ok || slices.Contains(path, id) {
			msg := "unknown required module"
			if ok {
				msg = "required module cycle"
			}
			return fmt.Errorf("%s: %s", msg, strings.Join(append(path, id), " -> "))
		}
		for _, req := range d.Requires {
			if err := visit(req, append(path, id)); err != nil {
				return err
			}
		}
		for _, opt := range d.Optional {
			if _, ok := index[opt]; !ok {
				return fmt.Errorf("%s -> unknown optional module %s", id, opt)
			}
		}
		visited[id] = true
		return nil
	}
	for _, d := range defs {
		if err := visit(d.ID, nil); err != nil {
			return err
		}
	}
	seen := map[string]string{}
	for _, b := range entries {
		k := b.Kind + " " + b.Name
		if _, ok := index[b.Owner]; !ok {
			return fmt.Errorf("%s -> unknown owner %q", k, b.Owner)
		}
		if old, exists := seen[k]; exists {
			return fmt.Errorf("duplicate %s: %s and %s", k, old, b.Owner)
		}
		seen[k] = b.Owner
	}
	return nil
}

var ownership = func() map[string]string {
	m := map[string]string{}
	for _, b := range Entries() {
		m[b.Kind+" "+b.Name] = b.Owner
	}
	return m
}()

func Owner(kind, name string) string { return ownership[kind+" "+name] }

// Installation and initial selection are immutable. Runtime changes publish
// one snapshot shared by routers, schedulers and the embedded worker.
// A nil plan is the unfiltered gateway for migration comparisons.
type Plan struct {
	installed, enabled map[string]bool
	admission          sync.RWMutex
	state              atomic.Pointer[runtimeState]
}

func Resolve(config string) (*Plan, error) {
	ds := Definitions()
	if err := Validate(ds, Entries()); err != nil {
		return nil, err
	}
	all := map[string]Definition{}
	p := &Plan{enabled: map[string]bool{}}
	for _, d := range ds {
		all[d.ID] = d
		if config == "" || config == "*" {
			p.enabled[d.ID] = true
		}
	}
	if len(p.enabled) == 0 {
		for _, part := range strings.Split(config, ",") {
			name := strings.TrimSpace(part)
			if _, ok := all[name]; !ok {
				return nil, fmt.Errorf("unknown VEYOPS_MODULES entry %q", name)
			}
			if p.enabled[name] {
				return nil, fmt.Errorf("duplicate VEYOPS_MODULES entry %q", name)
			}
			p.enabled[name] = true
		}
	}
	if !p.enabled["access"] {
		return nil, fmt.Errorf("VEYOPS_MODULES requires access and core")
	}
	for _, d := range ds {
		if !p.enabled[d.ID] {
			continue
		}
		for _, req := range d.Requires {
			if !p.enabled[req] {
				return nil, fmt.Errorf("VEYOPS_MODULES: %s -> %s is missing; enable %s or disable %s", d.ID, req, req, d.ID)
			}
		}
	}
	p.installed = maps.Clone(p.enabled)
	return p, nil
}
func (p *Plan) Installed(id string) bool { return p == nil || p.installed[id] }
func (p *Plan) InstalledNames() []string {
	if p == nil {
		return p.Names()
	}
	return slices.Sorted(maps.Keys(p.installed))
}
func (p *Plan) Has(id string) bool { return p == nil || p.current().enabled[id] }
func (p *Plan) Names() []string {
	if p == nil {
		p, _ = Resolve("")
	}
	return slices.Sorted(maps.Keys(p.current().enabled))
}
func (p *Plan) Degraded() map[string][]string {
	missing := map[string][]string{}
	for _, d := range Definitions() {
		if p.Has(d.ID) {
			for _, opt := range d.Optional {
				if !p.Has(opt) {
					missing[d.ID] = append(missing[d.ID], opt)
				}
			}
		}
	}
	return missing
}
func (p *Plan) Allows(kind, name string) bool {
	if p == nil {
		return true
	}
	if !p.Has(Owner(kind, name)) {
		return false
	}
	switch kind + " " + name {
	case "timer SampleDueAddresses", "timer DiscoverRuntimes", "timer AdvanceExternalJobs", "legacy address-sampling", "legacy runtime-discovery", "legacy external-jobs", "subscription external.receipt":
		return p.Has("delivery")
	case "timer CollectDueServiceLogs", "timer PruneServiceLogs":
		return p.Has("monitor")
	case "subscription device.log":
		return p.Has("nodes") && (p.Has("mqtt") || p.Has("wss") || p.Has("https"))
	case "timer FlowNoticeSweep", "subscription flow.notice":
		return p.Has("flows")
	case "timer AgentFailureSweep", "subscription task.failure":
		return p.Has("delivery") && p.Has("operations")
	case "task NODE_ACTION", "subscription node.receipt":
		return p.Has("https") || p.Has("mqtt") || p.Has("wss")
	case "subscription node.report":
		return p.Has("https") || p.Has("mqtt") || p.Has("wss")
	case "tool manage_image":
		return p.Has("operations")
	}
	return true
}
func (p *Plan) Bindings(kind string) []string {
	out := []string{}
	for _, b := range Entries() {
		if b.Kind == kind && p.Allows(kind, b.Name) {
			out = append(out, b.Name)
		}
	}
	slices.Sort(out)
	return out
}
