package modules

import (
	"fmt"
	"slices"
	"strings"
)

const Schema = 1

type Preset struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Modules []string `json:"modules"`
}

// These are user choices, before adding required dependencies. A preset can
// change between versions. Installation therefore writes the selected roots,
// not a reference which could silently expand on upgrade.
func Presets() []Preset {
	all := []string{}
	for _, d := range Definitions() {
		all = append(all, d.ID)
	}
	return []Preset{
		{"delivery", "构建部署", []string{"projects", "nodes", "delivery", "operations", "containers", "notifications"}},
		{"operations", "服务器运维", []string{"operations", "actions", "containers", "monitor", "logs", "notifications"}},
		{"monitor", "独立服务监控", []string{"monitor", "logs", "notifications"}},
		{"iot", "物联控制", []string{"actions", "telemetry", "events", "logs", "https", "mqtt", "wss", "flows", "notifications"}},
		{"full", "完整平台", all},
	}
}

type Installation struct {
	Version int      `json:"version"`
	Preset  string   `json:"preset"`
	Install []string `json:"install"`
	Enable  []string `json:"enable"`
	Exclude []string `json:"exclude"`
}

func NewInstallation(name string) (Installation, error) {
	for _, preset := range Presets() {
		if preset.ID == name {
			return Installation{Schema, name, preset.Modules, slices.Clone(preset.Modules), []string{}}, nil
		}
	}
	return Installation{}, fmt.Errorf("未知预设 %q，请运行 veyops modules presets", name)
}

type Summary struct {
	Configuration   Installation        `json:"configuration"`
	Installed       []string            `json:"installed"`
	Enabled         []string            `json:"enabled"`
	Required        []string            `json:"required"`
	Inactive        []string            `json:"inactive"`
	MissingOptional map[string][]string `json:"missingOptional"`
	Timers          []string            `json:"timers"`
	Tasks           []string            `json:"taskTypes"`
	Subscriptions   []string            `json:"subscriptions"`
}

func (s Installation) Summary(p *Plan) Summary {
	names := p.Names()
	return Summary{s, p.InstalledNames(), names, difference(names, s.Enable), difference(p.InstalledNames(), names), p.Degraded(), p.Bindings("timer"), p.Bindings("task"), p.Bindings("subscription")}
}

func difference(values, remove []string) []string {
	out := []string{}
	for _, v := range values {
		if !slices.Contains(remove, v) {
			out = append(out, v)
		}
	}
	return out
}

type Diff struct {
	Install []string `json:"install"`
	Remove  []string `json:"remove"`
	Enable  []string `json:"enable"`
	Disable []string `json:"disable"`
}

func Changes(before, after *Plan) Diff {
	return Diff{difference(after.InstalledNames(), before.InstalledNames()), difference(before.InstalledNames(), after.InstalledNames()), difference(after.Names(), before.Names()), difference(before.Names(), after.Names())}
}

// Expand requires before comparing the two sets. Optional capabilities are
// diagnostics only. Enabling a feature must never silently install anything.
func (s Installation) Resolve() (*Plan, error) {
	return s.resolve(Definitions())
}

func (s Installation) resolve(defs []Definition) (*Plan, error) {
	if err := Validate(defs, Entries()); err != nil {
		return nil, err
	}
	if s.Version != Schema || len(s.Install) == 0 || s.Enable == nil || s.Exclude == nil {
		return nil, fmt.Errorf("模块清单需要 version=%d、非空 install、enable、exclude 数组", Schema)
	}
	if s.Preset != "custom" {
		if _, err := NewInstallation(s.Preset); err != nil {
			return nil, err
		}
	}
	index := make(map[string]Definition, len(defs))
	for _, d := range defs {
		index[d.ID] = d
	}
	for _, field := range []struct {
		name string
		list []string
	}{{"install", s.Install}, {"enable", s.Enable}, {"exclude", s.Exclude}} {
		seen := map[string]bool{}
		for _, id := range field.list {
			if index[id].ID == "" || seen[id] {
				return nil, fmt.Errorf("请核对 %s，模块 %q 不存在或重复", field.name, id)
			}
			seen[id] = true
		}
	}
	installed, err := expand(index, s.Install, s.Exclude, nil)
	if err != nil {
		return nil, err
	}
	enabled, err := expand(index, s.Enable, s.Exclude, installed)
	if err != nil {
		return nil, err
	}
	return &Plan{installed: installed, enabled: enabled}, nil
}

func expand(index map[string]Definition, roots, excluded []string, installed map[string]bool) (map[string]bool, error) {
	out := map[string]bool{}
	var visit func(string, []string) error
	visit = func(id string, parents []string) error {
		if out[id] {
			return nil
		}
		path := append(parents, id)
		if slices.Contains(excluded, id) {
			return fmt.Errorf("模块依赖 %s 与 exclude 冲突，请移除对 %s 的排除或移除依赖项", strings.Join(path, " -> "), id)
		}
		if installed != nil && !installed[id] {
			return fmt.Errorf("模块 %s 未安装，请先将 %s 加入 install 或从 enable 移除依赖项", strings.Join(path, " -> "), id)
		}
		out[id] = true
		for _, dep := range index[id].Requires {
			if err := visit(dep, path); err != nil {
				return err
			}
		}
		return nil
	}
	for _, root := range append([]string{"access"}, roots...) {
		if err := visit(root, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}
