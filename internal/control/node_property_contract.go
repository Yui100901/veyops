package control

import (
	"slices"
	"strings"
)

type propertySetter struct {
	Key       string `json:"key"`
	Version   int    `json:"version"`
	Parameter string `json:"parameter"`
	Within    int    `json:"withinSeconds"`
}

// A setting points from a measurement to one pinned action input. Commands
// continue to use the action contract and are never synthesized on mismatch.
func (q *request) validateProperties(c nodeCapability) error {
	for _, f := range c.Fields {
		if c.Direction != "REPORT" {
			if f.Property != "" || f.Interval != 0 || f.SetBy != nil {
				return nodeFieldError(f.Key, "仅上报能力支持观测属性")
			}
			continue
		}
		if !slices.Contains([]string{"", "METRIC", "STATE", "SETTING"}, f.Property) || f.Interval < 0 || f.Interval > 86400 {
			return nodeFieldError(f.Key, "请核对属性类型与采样周期")
		}
		if f.SetBy == nil && f.Property != "SETTING" {
			continue
		}
		v := f.SetBy
		if v == nil || f.Property != "SETTING" || v.Within < 1 || v.Within > 86400 || v.Version < 1 || !validNodeKey(v.Key) || !nodeFieldKey.MatchString(v.Parameter) || !slices.Contains([]string{"number", "integer", "boolean", "enum"}, f.Type) || secretMeta.MatchString(f.Key+v.Parameter) {
			return nodeFieldError(f.Key, "设置项需指定动作、版本、参数与核实时限，且必须为非敏感数值、开关或枚举")
		}
		a, e := q.nodeCapability(v.Key, v.Version)
		if e != nil || (c.State != "DISABLED" && a.State != "PUBLISHED") || a.Direction != "ACTION" || a.Builtin {
			return nodeFieldError(f.Key, "关联动作必须是已发布的设备动作版本")
		}
		matched := false
		for _, p := range a.Fields {
			if p.Key != v.Parameter || p.Type != f.Type || strings.TrimSpace(p.Unit) != strings.TrimSpace(f.Unit) {
				continue
			}
			if f.Min != nil && (p.Min == nil || *p.Min < *f.Min) || f.Max != nil && (p.Max == nil || *p.Max > *f.Max) {
				continue
			}
			matched = true
			for _, choice := range p.Options {
				if !slices.Contains(f.Options, choice) {
					matched = false
				}
			}
		}
		if !matched {
			return nodeFieldError(f.Key, "动作输入需符合属性类型、单位、选项与范围")
		}
	}
	for _, f := range c.Result {
		if f.Property != "" || f.Interval != 0 || f.SetBy != nil {
			return nodeFieldError(f.Key, "动作结果不能替代实测属性")
		}
	}
	return nil
}

func (f nodeField) period(interval int64) int64 {
	if f.Interval > 0 {
		return int64(f.Interval)
	}
	if interval > 0 {
		return interval
	}
	return 300
}
