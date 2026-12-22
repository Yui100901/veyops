package graphadvance

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/flowsteps"
)

// Recompute reachability, never the recorded decisions. Pending decisions
// leave all exits possible, but the ordinary join still waits for the parent.
func (r *route) reselect() error {
	for i, n := range r.graph {
		r.graph[i].Match = r.matches[n.ID]
	}
	selection, err := flowruntime.Select(r.graph, r.edges)
	if err != nil {
		return ErrUnsupported
	}
	r.Selection = selection
	return nil
}
func (r *route) choose(id, match string) error {
	if match == "" || !slices.ContainsFunc(r.edges, func(e flowruntime.Edge) bool { return e.From == id && e.When == match }) {
		return ErrUnsupported
	}
	r.matches[id] = match
	return r.reselect()
}
func (run *execution) restoreDecisions() error {
	for _, id := range run.route.Order {
		n := run.nodes[id]
		if !run.route.pending[id] || n.status != "SUCCESS" {
			continue
		}
		var out object
		if !n.output.Valid || json.Unmarshal([]byte(n.output.String), &out) != nil {
			return ErrUnsupported
		}
		if err := run.route.choose(id, text(out["branchId"])); err != nil {
			return err
		}
	}
	return nil
}

func (run *execution) readField(ref object) (any, string) {
	key, typ := text(ref["key"]), text(ref["type"])
	var value any
	switch ref["from"] {
	case "PARAMETER":
		for _, entry := range list(run.route.environment["runtimeInputs"]) {
			if obj(entry)["key"] == key {
				value = obj(entry)["value"]
				break
			}
		}
	case "SYSTEM":
		value = obj(run.route.environment["variables"])[key]
	case "PROJECT":
		value = obj(run.route.environment["projectInputs"])[key]
	case "EVENT":
		value = run.trigger[key]
	case "STEP":
		producer := run.nodes[text(ref["nodeId"])]
		if producer == nil {
			return nil, "FAILED"
		}
		switch producer.status {
		case "SKIPPED":
			return nil, "SKIPPED"
		case "SUCCESS":
		default:
			return nil, "FAILED"
		}
		var out object
		if producer.output.Valid && json.Unmarshal([]byte(producer.output.String), &out) != nil {
			return nil, "FAILED"
		}
		if quality := text(out["quality"]); quality != "" && quality != "GOOD" && key != "quality" {
			if !slices.Contains(flowsteps.Qualities, quality) {
				quality = "UNKNOWN"
			}
			return nil, quality
		}
		value = out[key]
	}
	if value == nil {
		return nil, "MISSING"
	}
	if !flowsteps.Scalar(typ, value) || flowsteps.Sensitive(value) {
		return nil, "FAILED"
	}
	return value, "GOOD"
}
func (run *execution) readFields(def object) (object, object, bool) {
	values, evidence := object{}, object{}
	for _, raw := range list(def["reads"]) {
		ref := obj(raw)
		name := text(ref["as"])
		v, quality := run.readField(ref)
		info := maps.Clone(ref)
		info["quality"] = quality
		evidence[name] = info
		if quality != "GOOD" {
			if ref["onMissing"] == "FAIL" {
				return nil, evidence, false
			}
			continue
		}
		values[name], info["value"] = v, v
	}
	return values, evidence, true
}
func compareInput(c object, kind string, value any, quality string) bool {
	op, raw := text(c["op"]), text(c["value"])
	if op == "QUALITY" {
		return quality == raw
	}
	if quality != "GOOD" {
		return false
	}
	target, ok := flowsteps.Literal(kind, raw)
	if !ok {
		return false
	}
	switch op {
	case "EQ", "":
		return value == target
	case "NE":
		return value != target
	}
	v, vok := value.(float64)
	x, xok := target.(float64)
	if !vok || !xok {
		return false
	}
	switch op {
	case "GT":
		return v > x
	case "GTE":
		return v >= x
	case "LT":
		return v < x
	case "LTE":
		return v <= x
	}
	return false
}
func judge(def, info object) string {
	for _, raw := range list(obj(def["branch"])["cases"]) {
		c := obj(raw)
		if compareInput(c, text(info["type"]), info["value"], text(info["quality"])) {
			return "CASE:" + text(c["id"])
		}
	}
	if info["quality"] == "GOOD" {
		return "DEFAULT"
	}
	return ""
}
func inputSummary(values object) string {
	var result []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		result = append(result, fmt.Sprintf("%s=%v", name, values[name]))
	}
	if len(result) == 0 {
		return ""
	}
	return " · " + strings.Join(result, " · ")
}
