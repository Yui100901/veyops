// Package flowsteps describes the steps compiled into this binary. The wire
// format contains only a type and version. It can never select executable code,
// override a resource declaration, or install a provider.
package flowsteps

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type Object = map[string]any
type Field struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Type      string `json:"type"`
	Required  bool   `json:"required,omitempty"`
	Sensitive bool   `json:"sensitive,omitempty"`
}
type Descriptor struct {
	Provider    string   `json:"provider"`
	Type        string   `json:"type"`
	Version     int      `json:"version"`
	Label       string   `json:"label"`
	Inputs      []Field  `json:"inputs"`
	Outputs     []Field  `json:"outputs"`
	Modules     []string `json:"modules"`
	Permissions []string `json:"permissions"`
	Resources   []string `json:"resources"`
	Effect      string   `json:"effect"`
	Timeout     int      `json:"timeoutSeconds"`
	Recovery    string   `json:"recovery"`
	Editor      string   `json:"editor"`
	Historical  bool     `json:"historical,omitempty"`
	Unavailable string   `json:"unavailable,omitempty"`
}
type Step struct {
	Descriptor
	// Handler selects a runner protocol, not a user-defined operation name.
	Handler  string
	Validate func(node Object, sources int) (field, message string)
	Program  func(node Object) (Program, bool)
	Pure     func(settings Object) (Object, error)
}
type key struct {
	name    string
	version int
}

var registry = map[key]Step{}
var mu sync.RWMutex
var validName = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,63}$")
var validField = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_]{0,63}$")

func clone(d Descriptor) Descriptor {
	d.Inputs = slices.Clone(d.Inputs)
	d.Outputs = slices.Clone(d.Outputs)
	d.Modules = slices.Clone(d.Modules)
	d.Permissions = slices.Clone(d.Permissions)
	d.Resources = slices.Clone(d.Resources)
	return d
}
func register(s Step) {
	mu.Lock()
	defer mu.Unlock()
	k := key{s.Type, s.Version}
	if !validName.MatchString(s.Type) || s.Type == "FUNCTION" || s.Version < 1 || s.Provider == "" || s.Handler == "" || s.Label == "" || registry[k].Type != "" {
		panic("invalid or duplicate step " + s.Type)
	}
	s.Descriptor = clone(s.Descriptor)
	registry[k] = s
}

// RegisterPure is for trusted Go providers. Pure callbacks have no run,
// database, credentials, or worker handle. Only declared scalar I/O crosses
// this boundary. Side effects require a separate fenced worker protocol.
func RegisterPure(d Descriptor, run func(Object) (Object, error)) {
	if run == nil {
		panic("missing implementation")
	}
	for _, fields := range [][]Field{d.Inputs, d.Outputs} {
		seen := map[string]bool{}
		for _, f := range fields {
			if !validField.MatchString(f.Key) || seen[f.Key] || f.Sensitive || !slices.Contains([]string{"TEXT", "NUMBER", "BOOLEAN"}, f.Type) {
				panic("invalid pure step field")
			}
			seen[f.Key] = true
		}
	}
	d.Modules = []string{d.Provider}
	d.Permissions = []string{"flow.run"}
	d.Editor = "FIELDS"
	d.Historical = false
	d.Unavailable = ""
	d.Resources = []string{}
	d.Recovery = "TRANSACTION"
	d.Effect = "NONE"
	d.Timeout = 1
	register(Step{Descriptor: d, Handler: "PURE", Pure: run})
}
func Lookup(name string, version int) (Step, bool) {
	mu.RLock()
	defer mu.RUnlock()
	s, ok := registry[key{name, version}]
	s.Descriptor = clone(s.Descriptor)
	return s, ok
}
func Known(name string) bool {
	mu.RLock()
	defer mu.RUnlock()
	for k := range registry {
		if k.name == name {
			return true
		}
	}
	return false
}
func Identity(n Object) (string, int) {
	name, _ := n["type"].(string)
	if name == "FUNCTION" {
		name, _ = n["operation"].(string)
	}
	v := 1
	if raw, present := n["stepVersion"]; present {
		switch x := raw.(type) {
		case float64:
			if x != math.Trunc(x) || x < 1 || x > 2147483647 {
				return name, 0
			}
			v = int(x)
		case int:
			v = x
		default:
			return name, 0
		}
	}
	return name, v
}
func (d Descriptor) Missing(has func(string) bool) string {
	if has != nil {
		for _, m := range d.Modules {
			if !has(m) {
				return "未启用步骤提供模块 " + m
			}
		}
	}
	return ""
}
func Resolve(n Object, has func(string) bool) (Step, string) {
	name, v := Identity(n)
	s, ok := Lookup(name, v)
	if !ok {
		return Step{}, fmt.Sprintf("未注册步骤 %s v%d", name, v)
	}
	if s.Editor == "OPERATION" {
		outputs := obj(obj(n["operationCall"])["outputs"])
		for _, key := range slices.Sorted(maps.Keys(outputs)) {
			typ, _ := outputs[key].(string)
			if PublicKey(key) && slices.Contains([]string{"TEXT", "NUMBER", "BOOLEAN"}, typ) {
				s.Outputs = append(s.Outputs, field(key, typ))
			}
		}
	}
	return s, s.Missing(has)
}
func Catalog(has func(string) bool) []Descriptor {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Descriptor, 0, len(registry))
	for _, s := range registry {
		d := clone(s.Descriptor)
		d.Unavailable = d.Missing(has)
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b Descriptor) int {
		if a.Type == b.Type {
			return b.Version - a.Version
		}
		return strings.Compare(a.Type, b.Type)
	})
	return out
}
func Scalar(kind string, v any) bool {
	switch t := v.(type) {
	case string:
		return kind == "TEXT" && len(t) <= 4096 && !strings.ContainsRune(t, 0)
	case bool:
		return kind == "BOOLEAN"
	case float64:
		return kind == "NUMBER" && !math.IsInf(t, 0) && !math.IsNaN(t)
	}
	return false
}
func Check(fields []Field, values Object, required bool) string {
	left := len(values)
	for _, f := range fields {
		v, ok := values[f.Key]
		if !ok {
			if required && f.Required {
				return "请填写" + f.Label
			}
			continue
		}
		if !Scalar(f.Type, v) {
			return f.Label + "的类型应为 " + f.Type
		}
		left--
	}
	if left != 0 {
		return "包含步骤未声明的字段"
	}
	return ""
}
func (s Step) CheckSettings(n Object, required bool) string {
	if s.Editor != "FIELDS" {
		if n["settings"] != nil {
			return "此步骤不接受自定义参数"
		}
		return ""
	}
	fields := slices.Clone(s.Inputs)
	for _, r := range list(n, "reads") {
		as := str(obj(r), "as")
		for i := range fields {
			if fields[i].Key == as {
				fields[i].Required = false
			}
		}
	}
	return Check(fields, obj(n["settings"]), required)
}
func obj(raw any) Object            { m, _ := raw.(Object); return m }
func str(m Object, k string) string { s, _ := m[k].(string); return s }
func field(name, typ string) Field  { return Field{Key: name, Label: name, Type: typ} }
func base(provider, name, label, handler string) Step {
	return Step{Descriptor: Descriptor{Provider: provider, Type: name, Version: 1, Label: label, Editor: "NATIVE", Modules: []string{provider}, Resources: []string{}, Permissions: []string{"flow.run"}, Effect: "NONE", Recovery: "TRANSACTION", Inputs: []Field{}, Outputs: []Field{}}, Handler: handler}
}
