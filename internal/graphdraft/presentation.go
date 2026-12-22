package graphdraft

import (
	_ "embed"
	"encoding/json"
	"maps"
	"reflect"
)

//go:embed catalog.json
var Catalog json.RawMessage

type FirstReleaseNodes struct {
	Delivery, BuildOnly, DeployOnly      string
	Build, Deploy, BuildEnd, DeliveryEnd string
}

func FirstRelease(def Object) bool {
	_, ok := FirstReleaseRoles(def)
	return ok
}

func FirstReleaseRoles(def Object) (FirstReleaseNodes, bool) {
	var roles FirstReleaseNodes
	flows := list(def, "flows")
	canvas, _ := def["canvas"].(Object)
	if str(canvas, "model") != "FLOW_V2" || len(flows) != 3 {
		return roles, false
	}
	var main Object
	for _, raw := range flows {
		flow, _ := raw.(Object)
		first := map[string]string{}
		types := map[string]string{}
		for _, raw := range list(flow, "nodes") {
			n, _ := raw.(Object)
			id, kind := str(n, "id"), str(n, "type")
			if first[kind] == "" {
				first[kind] = id
			}
			types[id] = kind
		}
		switch {
		case first["BUILD"] != "" && first["SHELL"] != "":
			main = flow
			roles.Delivery, roles.DeliveryEnd = str(flow, "id"), first["END"]
		case first["BUILD"] != "":
			roles.BuildOnly, roles.Build, roles.BuildEnd = str(flow, "id"), first["BUILD"], first["END"]
		case first["SHELL"] != "":
			roles.DeployOnly = str(flow, "id")
			for _, v := range list(flow, "edges") {
				e, _ := v.(Object)
				if str(e, "from") == first["START"] && types[str(e, "to")] == "SHELL" {
					roles.Deploy = str(e, "to")
					break
				}
			}
		}
	}
	if roles.BuildEnd == "" || roles.DeliveryEnd == "" || roles.Deploy == "" || roles.Build == "" {
		return roles, false
	}
	foundBuild, foundDeploy := false, false
	for _, v := range list(main, "nodes") {
		n, _ := v.(Object)
		foundBuild = foundBuild || str(n, "id") == roles.Build
		foundDeploy = foundDeploy || str(n, "id") == roles.Deploy
	}
	if !foundBuild || !foundDeploy {
		return roles, false
	}
	for _, raw := range list(canvas, "nodes") {
		n, _ := raw.(Object)
		s, _ := n["start"].(Object)
		end, _ := n["finish"].(Object)
		build, _ := n["build"].(Object)
		shell, _ := n["shell"].(Object)
		if s["execution"] != nil || s["release"] != nil || len(list(s, "artifacts"))+len(list(end, "artifacts")) > 0 || str(build, "buildCommand") != "" || str(build, "installCommand") != "" || str(shell, "command") != "" {
			return roles, false
		}
		for _, raw := range list(s, "sources") {
			src, _ := raw.(Object)
			if src["repositoryId"] != nil || src["ref"] != nil || src["submodules"] != nil || src["lfs"] != nil {
				return roles, false
			}
		}
	}
	return roles, true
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
