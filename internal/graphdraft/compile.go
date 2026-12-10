// Package graphdraft compiles the editable FLOW_V2 canvas. Runtime projections are
// derived exclusively from the selected start/end pairs and never from client flows.
package graphdraft

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type Object = map[string]any
type Issue struct {
	Flow    string `json:"flowId,omitempty"`
	Node    string `json:"nodeId,omitempty"`
	Field   string `json:"fieldId,omitempty"`
	Message string `json:"message"`
}

func (i *Issue) Error() string      { return i.Message }
func str(o Object, k string) string { s, _ := o[k].(string); return s }
func list(o Object, k string) []any { v, _ := o[k].([]any); return v }

type edge struct {
	from, to, when string
	data           Object
}
type graph struct {
	nodes map[string]Object
	out   map[string][]int
	edges []edge
}
type scope struct {
	start, end string
	included   map[int]bool
	allowed    map[string][]int
	selection  map[string]bool
}

func walk(start string, next func(string) []string) map[string]bool {
	visited := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, n := range next(id) {
			if !visited[n] {
				visited[n] = true
				queue = append(queue, n)
			}
		}
	}
	return visited
}
func (g graph) scope(p Object) (scope, error) {
	s := scope{start: str(p, "startId"), end: str(p, "endId"), included: map[int]bool{}, allowed: maps.Clone(g.out), selection: map[string]bool{}}
	if str(g.nodes[s.start], "type") != "START" || str(g.nodes[s.end], "type") != "END" {
		return s, &Issue{s.start, s.start, "endId", "执行流必须配对画布中的开始和结束节点"}
	}
	if raw, ok := p["edgeSelections"]; ok {
		sel, ok := raw.(Object)
		if !ok {
			return s, &Issue{s.start, s.start, "edgeSelections", "选线配置无效"}
		}
		for id, value := range sel {
			targets, ok := value.([]any)
			if !ok || len(targets) == 0 || dynamic(g.nodes[id], g.out[id], g.edges) {
				return s, &Issue{s.start, id, "edgeSelections", "固定选线无效"}
			}
			indices := []int{}
			seen := map[string]bool{}
			for _, n := range g.out[id] {
				e := g.edges[n]
				if e.when == "" && slices.Contains(targets, any(e.to)) {
					indices = append(indices, n)
					seen[e.to] = true
				}
			}
			if len(seen) != len(targets) {
				return s, &Issue{s.start, id, "edgeSelections", "固定选线必须指向不同的普通出线"}
			}
			s.allowed[id] = indices
			s.selection[id] = true
		}
	}
	reverse := map[string][]string{}
	for id, edges := range s.allowed {
		for _, n := range edges {
			to := g.edges[n].to
			reverse[to] = append(reverse[to], id)
		}
	}
	ancestors := walk(s.end, func(id string) []string { return reverse[id] })
	walk(s.start, func(id string) []string {
		var next []string
		for _, n := range s.allowed[id] {
			e := g.edges[n]
			if ancestors[e.to] {
				s.included[n] = true
				next = append(next, e.to)
			}
		}
		return next
	})
	return s, nil
}
func dynamic(node Object, indices []int, edges []edge) bool {
	switch str(node, "type") {
	case "CONDITION", "SWITCH", "PARALLEL":
		return true
	case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT":
		for _, i := range indices {
			if edges[i].when != "" {
				return true
			}
		}
	}
	return false
}
func validOut(n Object, labels []string) bool {
	typ := str(n, "type")
	var want []string
	switch typ {
	case "CONDITION":
		if v, ok := n["branch"].(Object); ok {
			want = []string{"DEFAULT"}
			for _, raw := range list(v, "cases") {
				c, _ := raw.(Object)
				want = append(want, "CASE:"+str(c, "id"))
			}
		} else {
			want = []string{"TRUE", "FALSE"}
		}
	case "SWITCH":
		want = []string{"DEFAULT"}
		v, _ := n["switch"].(Object)
		for i := range list(v, "cases") {
			want = append(want, fmt.Sprintf("CASE:%d", i))
		}
	case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT":
		if slices.ContainsFunc(labels, func(s string) bool { return s != "" }) {
			want = []string{"SUCCESS", "PARTIAL_SUCCESS"}
		}
	}
	if want != nil {
		if len(labels) != len(want) {
			return false
		}
		for _, s := range want {
			if !slices.Contains(labels, s) {
				return false
			}
		}
		return true
	}
	if slices.ContainsFunc(labels, func(s string) bool { return s != "" }) {
		return false
	}
	if typ == "END" {
		return len(labels) == 0
	}
	if typ == "PARALLEL" {
		return len(labels) >= 2
	}
	return len(labels) > 0
}
func (g graph) derive(s scope, p Object, owners map[int]bool) (Object, error) {
	nodes, edges := []any{}, []any{}
	incoming := map[string]int{}
	adj := map[string][]string{}
	var err error
	visited := walk(s.start, func(id string) []string {
		node := g.nodes[id]
		nodes = append(nodes, node)
		var next, labels []string
		for _, n := range s.allowed[id] {
			e := g.edges[n]
			if !s.included[n] {
				if dynamic(node, g.out[id], g.edges) || s.selection[id] || !owners[n] {
					err = &Issue{s.start, id, "", "出线无法到达已配对的结束节点"}
				}
				continue
			}
			edges = append(edges, e.data)
			labels = append(labels, e.when)
			incoming[e.to]++
			next = append(next, e.to)
		}
		if !validOut(node, labels) {
			err = &Issue{s.start, id, "", "节点连线不完整，请检查入口与出口"}
		}
		adj[id] = next
		return next
	})
	if err != nil {
		return nil, err
	}
	if !visited[s.end] {
		return nil, &Issue{s.start, s.start, "", "没有通往所选结束节点的路径"}
	}
	for id := range s.selection {
		if !visited[id] {
			return nil, &Issue{s.start, id, "edgeSelections", "固定选线不在有效路径中"}
		}
	}
	queue := []string{s.start}
	count := 0
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		count++
		for _, to := range adj[id] {
			incoming[to]--
			if incoming[to] == 0 {
				queue = append(queue, to)
			}
		}
	}
	if count != len(visited) {
		return nil, &Issue{s.start, s.start, "", "执行流包含环"}
	}
	flow := Object{"id": s.start, "name": g.nodes[s.start]["name"], "model": "FLOW_V2", "nodes": nodes, "edges": edges}
	for _, key := range []string{"serviceId", "edgeSelections"} {
		if v, ok := p[key]; ok {
			flow[key] = v
		}
	}
	return flow, nil
}
func Compile(canvas Object, strict bool) (Object, error) {
	if str(canvas, "model") != "FLOW_V2" {
		return nil, &Issue{Field: "model", Message: "执行图仅支持 FLOW_V2 画布"}
	}
	g := graph{nodes: map[string]Object{}, out: map[string][]int{}}
	taken, refs := map[string]bool{}, map[string]bool{"start": true, "env": true, "trigger": true, "context": true}
	for _, k := range []string{"nodes", "templates", "edges", "endpoints"} {
		if _, ok := canvas[k].([]any); !ok {
			return nil, &Issue{Field: k, Message: "画布集合无效"}
		}
	}
	if len(list(canvas, "nodes")) > 500 || len(list(canvas, "templates")) > 100 || len(list(canvas, "edges")) > 1500 || len(list(canvas, "endpoints")) > 50 {
		return nil, &Issue{Message: "执行图超出大小限制"}
	}
	for _, k := range []string{"nodes", "templates"} {
		for _, raw := range list(canvas, k) {
			m, _ := raw.(Object)
			if ref := str(m, "referenceName"); ref != "" {
				refs[strings.ToLower(ref)] = true
			}
		}
	}
	for _, k := range []string{"nodes", "templates"} {
		for _, raw := range list(canvas, k) {
			n, _ := raw.(Object)
			id := str(n, "id")
			if id == "" || taken[id] {
				return nil, &Issue{Node: id, Message: "画布节点和功能节点库中的 ID 必须唯一"}
			}
			taken[id] = true
			if str(n, "referenceName") == "" {
				base := strings.ReplaceAll(strings.ToLower(str(n, "type")), "_", "-") + "-" + id[:min(len(id), 20)]
				ref := base
				for i := 2; refs[strings.ToLower(ref)]; i++ {
					ref = fmt.Sprintf("%s-%d", base, i)
				}
				refs[strings.ToLower(ref)] = true
				n["referenceName"] = ref
			}
			if k == "nodes" {
				if str(n, "type") == "FUNCTION" {
					n = maps.Clone(n)
					n["type"] = n["operation"]
					delete(n, "operation")
				}
				g.nodes[id] = n
			}
		}
	}
	seenEdges := map[[3]string]bool{}
	for _, raw := range list(canvas, "edges") {
		n, _ := raw.(Object)
		e := edge{str(n, "from"), str(n, "to"), str(n, "when"), n}
		key := [3]string{e.from, e.to, e.when}
		if g.nodes[e.from] == nil || g.nodes[e.to] == nil || e.to == e.from || str(g.nodes[e.from], "type") == "END" || str(g.nodes[e.to], "type") == "START" || seenEdges[key] {
			return nil, &Issue{Node: e.from, Message: "无效或重复的连线"}
		}
		seenEdges[key] = true
		g.out[e.from] = append(g.out[e.from], len(g.edges))
		g.edges = append(g.edges, e)
	}
	scopes := []scope{}
	owners := map[int]bool{}
	starts := map[string]bool{}
	points := list(canvas, "endpoints")
	for _, raw := range points {
		p, _ := raw.(Object)
		s, e := g.scope(p)
		if e != nil {
			return nil, e
		}
		if starts[s.start] {
			return nil, &Issue{Node: s.start, Message: "一个开始节点只能配对一个结束节点"}
		}
		starts[s.start] = true
		scopes = append(scopes, s)
		maps.Copy(owners, s.included)
	}
	flows := []any{}
	for i, s := range scopes {
		p, _ := points[i].(Object)
		flow, e := g.derive(s, p, owners)
		if e != nil {
			if strict {
				return nil, e
			}
			continue
		}
		flows = append(flows, flow)
	}
	if strict && len(flows) == 0 {
		return nil, &Issue{Message: "请选择至少一个有效执行流"}
	}
	return Object{"canvas": canvas, "flows": flows}, nil
}
