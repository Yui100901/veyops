package modules

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type runtimeState struct {
	enabled  map[string]bool
	draining []string
	revision int64
	changed  chan struct{}
}

func (p *Plan) current() *runtimeState {
	if s := p.state.Load(); s != nil {
		return s
	}
	p.state.CompareAndSwap(nil, &runtimeState{enabled: p.enabled, changed: make(chan struct{})})
	return p.state.Load()
}

// Potential describes the hooks that may be bound once, including those
// initially inactive. It is never used for authorization or dispatch.
func (p *Plan) Potential() *Plan {
	if p == nil {
		return nil
	}
	return &Plan{installed: p.installed, enabled: p.installed}
}
func (p *Plan) Initial() []string { return slices.Sorted(maps.Keys(p.enabled)) }
func (p *Plan) Revision() int64 {
	if p == nil {
		return 0
	}
	return p.current().revision
}
func (p *Plan) Draining(id string) bool { return p != nil && slices.Contains(p.current().draining, id) }
func (p *Plan) InDrain() bool           { return p != nil && len(p.current().draining) > 0 }
func (p *Plan) Receipt(id string) bool  { return p.Has(id) || p.Draining(id) }
func (p *Plan) Changed() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.current().changed
}

// Serialize new admissions with a change, never with a wait for a receipt.
// Acquired outside database transactions to maintain lock order.
func (p *Plan) Admit() func() {
	if p == nil {
		return func() {}
	}
	p.admission.RLock()
	return p.admission.RUnlock
}
func (p *Plan) Exclusive() func() {
	p.admission.Lock()
	return p.admission.Unlock
}

// Publish must run at startup or under Exclusive, after durable commit.
func (p *Plan) Publish(revision int64, enabled, draining []string) error {
	if len(enabled) == 0 {
		return fmt.Errorf("缺少基础模块")
	}
	resolved, e := Resolve(strings.Join(enabled, ","))
	if e != nil {
		return e
	}
	for _, id := range enabled {
		if !p.Installed(id) {
			return fmt.Errorf("模块 %q 未安装", id)
		}
	}
	for _, id := range draining {
		if !p.Installed(id) || resolved.Has(id) {
			return fmt.Errorf("无效的排空模块 %q", id)
		}
	}
	old := p.current()
	p.state.Store(&runtimeState{enabled: resolved.enabled, draining: slices.Clone(draining), revision: revision, changed: make(chan struct{})})
	close(old.changed)
	return nil
}

// Change computes the transitive dependency closure without mutating the plan.
// Enabling a feature includes its required providers. Disabling one includes
// every active dependent. Optional capabilities never expand this set.
func (p *Plan) Change(id, action string) (affected, enabled []string, err error) {
	if p == nil || !p.Installed(id) {
		return nil, nil, fmt.Errorf("模块未安装")
	}
	if id == "core" || id == "access" {
		return nil, nil, fmt.Errorf("基础平台与账号权限必须保留")
	}
	if action != "ENABLE" && action != "DISABLE" {
		return nil, nil, fmt.Errorf("无效的模块操作")
	}
	on := action == "ENABLE"
	s := p.current()
	if len(s.draining) > 0 || s.enabled[id] == on {
		return nil, nil, fmt.Errorf("模块已切换或仍在排空，请刷新状态")
	}
	next := maps.Clone(s.enabled)
	next[id] = on
	for changed := true; changed; {
		changed = false
		for _, d := range Definitions() {
			if !next[d.ID] {
				continue
			}
			for _, r := range d.Requires {
				if !next[r] {
					changed = true
					if on {
						next[r] = true
					} else {
						next[d.ID] = false
						break
					}
				}
			}
		}
	}
	for _, d := range Definitions() {
		if next[d.ID] != s.enabled[d.ID] {
			affected = append(affected, d.ID)
		}
		if next[d.ID] {
			enabled = append(enabled, d.ID)
		}
	}
	slices.Sort(affected)
	slices.Sort(enabled)
	return
}
