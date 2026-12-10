package graphdraft

import (
	_ "embed"
	"encoding/json"
	"maps"
	"reflect"
)

//go:embed catalog.json
var Catalog json.RawMessage

func FirstRelease(def Object) bool {
	flows := list(def, "flows")
	if len(flows) != 3 {
		return false
	}
	var buildID, deployID string
	var main Object
	for _, raw := range flows {
		f, _ := raw.(Object)
		var build, shell string
		for _, raw := range list(f, "nodes") {
			n, _ := raw.(Object)
			switch str(n, "type") {
			case "BUILD":
				if build == "" {
					build = str(n, "id")
				}
			case "SHELL":
				if shell == "" {
					shell = str(n, "id")
				}
			}
		}
		if build != "" && shell != "" {
			main = f
		} else if build != "" {
			buildID = build
		} else if shell != "" {
			for _, e := range list(f, "edges") {
				edge, _ := e.(Object)
				if str(edge, "from") == str(f, "id") && str(edge, "to") == shell {
					deployID = shell
				}
			}
		}
	}
	foundBuild, foundDeploy := false, false
	for _, raw := range list(main, "nodes") {
		n, _ := raw.(Object)
		foundBuild = foundBuild || str(n, "id") == buildID
		foundDeploy = foundDeploy || str(n, "id") == deployID
	}
	if !foundBuild || !foundDeploy {
		return false
	}
	canvas, _ := def["canvas"].(Object)
	for _, raw := range list(canvas, "nodes") {
		n, _ := raw.(Object)
		s, _ := n["start"].(Object)
		end, _ := n["finish"].(Object)
		build, _ := n["build"].(Object)
		shell, _ := n["shell"].(Object)
		if s["execution"] != nil || s["release"] != nil || len(list(s, "artifacts"))+len(list(end, "artifacts")) > 0 || str(build, "buildCommand") != "" || str(build, "installCommand") != "" || str(shell, "command") != "" {
			return false
		}
		for _, raw := range list(s, "sources") {
			src, _ := raw.(Object)
			if src["repositoryId"] != nil || src["ref"] != nil {
				return false
			}
		}
	}
	return true
}

// ApplyPositions updates only layout when the entire remaining canvas is identical.
func ApplyPositions(pub, draft Object) bool {
	before, _ := pub["canvas"].(Object)
	after, _ := draft["canvas"].(Object)
	if str(before, "model") != "FLOW_V2" || str(after, "model") != "FLOW_V2" {
		return false
	}
	strip := func(canvas Object) Object {
		c := maps.Clone(canvas)
		nodes := []any{}
		for _, raw := range list(c, "nodes") {
			n, _ := raw.(Object)
			n = maps.Clone(n)
			delete(n, "position")
			nodes = append(nodes, n)
		}
		c["nodes"] = nodes
		return c
	}
	if !reflect.DeepEqual(strip(before), strip(after)) {
		return false
	}
	positions := map[string]any{}
	for i, raw := range list(after, "nodes") {
		n, _ := raw.(Object)
		old := list(before, "nodes")[i].(Object)
		if !reflect.DeepEqual(old["position"], n["position"]) {
			positions[str(n, "id")] = n["position"]
		}
	}
	update := func(nodes []any) {
		for _, raw := range nodes {
			n, _ := raw.(Object)
			if p, ok := positions[str(n, "id")]; ok {
				if p == nil {
					delete(n, "position")
				} else {
					n["position"] = p
				}
			}
		}
	}
	update(list(before, "nodes"))
	for _, raw := range list(pub, "flows") {
		f, _ := raw.(Object)
		update(list(f, "nodes"))
	}
	return len(positions) > 0
}
