package graphadvance

import (
	"slices"

	"github.com/Yui100901/veyops/internal/flowruntime"
)

// ActiveInputs runs the same deterministic selector before artifact lookup
// and on resume. An unresolved fact keeps all possible branches in scope:
// one batch declaration must be safe for every destination.
func ActiveInputs(flow object, entries []any, variables object, value any) ([]any, error) {
	if !slices.ContainsFunc(entries, func(v any) bool { return obj(v)["consumerNodeId"] != nil }) {
		return entries, nil
	}
	snapshot := object{"inputs": object{"value": value, "parameters": variables}}
	var nodes []flowruntime.Node
	var edges []flowruntime.Edge
	valid := map[string]bool{}
	for _, v := range list(flow["nodes"]) {
		n := obj(v)
		node := flowruntime.Node{ID: text(n["id"]), Type: text(n["type"])}
		switch node.Type {
		case "CONDITION", "SWITCH":
			match, err := branch(flow, n, snapshot)
			if err != nil {
				return nil, err
			}
			node.Match = match
		case "SHELL", "CHECK", "BUILD":
			valid[node.ID] = true
		}
		nodes = append(nodes, node)
	}
	for _, v := range list(flow["edges"]) {
		e := obj(v)
		edges = append(edges, flowruntime.Edge{From: text(e["from"]), To: text(e["to"]), When: text(e["when"])})
	}
	sel, err := flowruntime.Select(nodes, edges)
	if err != nil {
		return nil, ErrUnsupported
	}
	var result []any
	for _, v := range entries {
		e := obj(v)
		if e["consumerNodeId"] != nil {
			id := text(e["consumerNodeId"])
			if e["source"] != "RUN_PARAMETER" || !valid[id] {
				return nil, ErrUnsupported
			}
			if !slices.Contains(sel.Selected, id) {
				continue
			}
		}
		result = append(result, v)
	}
	return result, nil
}
