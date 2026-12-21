package graphdraft

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// PresentStored transforms an in-memory copy for the editor. It never writes
// the converted layout or bindings back to the stored revision.
func PresentStored(def Object) bool {
	if def == nil {
		return false
	}
	canvas, _ := def["canvas"].(Object)
	if canvas == nil {
		canvas = legacyCanvas(list(def, "flows"))
		def["canvas"] = canvas
	}
	review := false
	if str(canvas, "model") == "FLOW_V2" {
		for _, key := range []string{"nodes", "templates"} {
			for _, v := range list(canvas, key) {
				if n, ok := v.(Object); ok && normalizeStoredNode(n) {
					review = true
				}
			}
		}
		for _, v := range list(def, "flows") {
			f, _ := v.(Object)
			for _, v := range list(f, "nodes") {
				if n, ok := v.(Object); ok && normalizeStoredNode(n) {
					review = true
				}
			}
		}
	}
	assignReferences(canvas)
	return review
}
func normalizeStoredNode(n Object) bool {
	review := false
	remove := func(o Object, keys ...string) {
		for _, k := range keys {
			if _, ok := o[k]; ok {
				delete(o, k)
				review = true
			}
		}
	}
	finish, _ := n["finish"].(Object)
	delete(finish, "excludePaths")
	delete(finish, "retention")
	build, _ := n["build"].(Object)
	remove(build, "buildImage")
	start, _ := n["start"].(Object)
	exec, _ := start["execution"].(Object)
	release, _ := start["release"].(Object)
	targets, _ := release["targets"].(Object)
	hosts := list(targets, "serverIds")
	if str(exec, "serverId") == "" && str(exec, "groupId") == "" && exec["location"] != "MANAGER" && len(hosts) == 1 && len(list(targets, "groupIds")) == 0 {
		if exec == nil {
			exec = Object{}
			start["execution"] = exec
		}
		exec["serverId"] = hosts[0]
	}
	remove(exec, "location", "groupId")
	delete(release, "deployPath")
	remove(release, "targets", "reuseExecutionServer", "contentPath")
	for _, v := range list(start, "sources") {
		src, _ := v.(Object)
		remove(src, "parentDirectory", "allowRefOverride")
	}
	return review
}

func assignReferences(canvas Object) {
	used := map[string]bool{"start": true, "env": true, "trigger": true, "context": true}
	for _, k := range []string{"nodes", "templates"} {
		for _, v := range list(canvas, k) {
			n, _ := v.(Object)
			used[strings.ToLower(str(n, "referenceName"))] = true
		}
	}
	for _, k := range []string{"nodes", "templates"} {
		for _, v := range list(canvas, k) {
			n, _ := v.(Object)
			if n == nil || str(n, "referenceName") != "" {
				continue
			}
			id := str(n, "id")
			base := strings.ReplaceAll(strings.ToLower(str(n, "type")), "_", "-") + "-" + id[:min(20, len(id))]
			ref := base
			for suffix := 2; used[strings.ToLower(ref)]; suffix++ {
				ref = fmt.Sprintf("%s-%d", base, suffix)
			}
			used[strings.ToLower(ref)] = true
			n["referenceName"] = ref
		}
	}
}

type legacyIDs map[string]string

func (m legacyIDs) id(id string) string {
	if s, ok := m[id]; ok {
		return s
	}
	return id
}

func (m legacyIDs) binding(v any) any {
	b, ok := v.(Object)
	if !ok {
		return v
	}
	out := maps.Clone(b)
	switch b["kind"] {
	case "OUTPUT":
		out["nodeId"] = m.id(str(b, "nodeId"))
	case "AS_GIT_REF":
		out["source"] = m.binding(b["source"])
	case "PROJECT_VALUE":
		if s, ok := b["source"].(Object); ok {
			source := maps.Clone(s)
			if id, ok := s["nodeId"].(string); ok {
				source["nodeId"] = m.id(id)
			}
			out["source"] = source
		}
	case "FIRST_AVAILABLE":
		sources := []any{}
		for _, src := range list(b, "sources") {
			sources = append(sources, m.binding(src))
		}
		out["sources"] = sources
	}
	return out
}
func (m legacyIDs) bindings(v any) Object {
	fields, _ := v.(Object)
	out := Object{}
	for key, b := range fields {
		out[key] = m.binding(b)
	}
	return out
}
func (m legacyIDs) endpoint(flow Object, end string) Object {
	ep := Object{"startId": flow["id"], "endId": end}
	if s, ok := flow["serviceId"]; ok {
		ep["serviceId"] = s
	}
	if v := flow["outputBindings"]; v != nil {
		ep["outputBindings"] = m.bindings(v)
	}
	for _, k := range []string{"inputBindings", "environmentBindings"} {
		if fields, ok := flow[k].(Object); ok {
			bindings := Object{}
			for id, value := range fields {
				bindings[m.id(id)] = m.bindings(value)
			}
			ep[k] = bindings
		}
	}
	if edges, ok := flow["edgeSelections"].(Object); ok {
		selected := Object{}
		for from, raw := range edges {
			ids, _ := raw.([]any)
			to := []any{}
			for _, v := range ids {
				if id, ok := v.(string); ok {
					to = append(to, m.id(id))
				}
			}
			selected[m.id(from)] = to
		}
		ep["edgeSelections"] = selected
	}
	return ep
}

func legacyCanvas(flows []any) Object {
	taken := map[string]bool{}
	for _, v := range flows {
		f, _ := v.(Object)
		taken[str(f, "id")] = true
	}
	nodes, edges, endpoints := []any{}, []any{}, []any{}
	for _, v := range flows {
		flow, _ := v.(Object)
		ids := legacyIDs{}
		for _, raw := range list(flow, "nodes") {
			n, _ := raw.(Object)
			id := str(n, "id")
			next := id
			if n["type"] == "START" {
				next = str(flow, "id")
			} else {
				if taken[next] {
					b, _ := json.Marshal([]string{str(flow, "id"), id})
					hash := sha256.Sum256(b)
					for suffix := 1; taken[next]; suffix++ {
						next = fmt.Sprintf("canvas-%x-%d", hash[:12], suffix)
					}
				}
				taken[next] = true
			}
			ids[id] = next
		}
		for _, raw := range list(flow, "nodes") {
			original, ok := raw.(Object)
			if !ok {
				continue
			}
			n := maps.Clone(original)
			n["id"] = ids.id(str(n, "id"))
			if n["type"] == "START" {
				n["name"] = flow["name"]
			}
			if start, ok := n["start"].(Object); ok {
				start = maps.Clone(start)
				if d, ok := start["deployment"].(Object); ok {
					d = maps.Clone(d)
					for _, k := range []string{"writeNodeId", "verificationNodeId"} {
						if id, ok := d[k].(string); ok {
							d[k] = ids.id(id)
						}
					}
					start["deployment"] = d
				}
				if entries := list(start, "artifacts"); entries != nil {
					copyEntries := append([]any{}, entries...)
					for i, entry := range entries {
						input, _ := entry.(Object)
						if id, ok := input["consumerNodeId"].(string); ok {
							ref := maps.Clone(input)
							ref["consumerNodeId"] = ids.id(id)
							copyEntries[i] = ref
						}
					}
					start["artifacts"] = copyEntries
				}
				n["start"] = start
			}
			if a, ok := n["approval"].(Object); ok {
				a = maps.Clone(a)
				for _, k := range []string{"buildNodeId", "releaseNodeId"} {
					if id, ok := a[k].(string); ok {
						a[k] = ids.id(id)
					}
				}
				n["approval"] = a
			}
			nodes = append(nodes, n)
			if n["type"] == "END" {
				endpoints = append(endpoints, ids.endpoint(flow, str(n, "id")))
			}
		}
		for _, raw := range list(flow, "edges") {
			if e, ok := raw.(Object); ok {
				edge := maps.Clone(e)
				edge["from"], edge["to"] = ids.id(str(e, "from")), ids.id(str(e, "to"))
				edges = append(edges, edge)
			}
		}
	}
	return Object{"nodes": nodes, "templates": []any{}, "edges": edges, "endpoints": endpoints}
}
