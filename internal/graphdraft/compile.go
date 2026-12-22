// Package graphdraft compiles the editable FLOW_V2 canvas. Runtime projections are
// derived exclusively from the selected start/end pairs and never from client flows.
package graphdraft

import (
	"fmt"
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

type Object = map[string]any
type Issue struct {
	Flow     string `json:"flowId,omitempty"`
	Node     string `json:"nodeId,omitempty"`
	Field    string `json:"fieldId,omitempty"`
	Message  string `json:"message"`
	Edge     Object `json:"edge,omitempty"`
	Section  string `json:"fieldSection,omitempty"`
	Severity string `json:"severity,omitempty"`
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
		return s, &Issue{Flow: s.start, Node: s.start, Field: "endId", Message: "执行流必须配对画布中的开始和结束节点"}
	}
	if raw, ok := p["edgeSelections"]; ok {
		sel, ok := raw.(Object)
		if !ok {
			return s, &Issue{Flow: s.start, Node: s.start, Field: "edgeSelections", Message: "选线配置无效"}
		}
		for id, value := range sel {
			targets, ok := value.([]any)
			if !ok || len(targets) == 0 || dynamic(g.nodes[id], g.out[id], g.edges) {
				return s, &Issue{Flow: s.start, Node: id, Field: "edgeSelections", Message: "固定选线无效"}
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
				return s, &Issue{Flow: s.start, Node: id, Field: "edgeSelections", Message: "固定选线必须指向不同的普通出线"}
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
	if len(flowsteps.Outlets(str(node, "type"))) > 0 {
		return true
	}
	switch str(node, "type") {
	case "CONDITION", "SWITCH", "PARALLEL":
		return true
	case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT":
		for _, i := range indices {
			if edges[i].when == "SUCCESS" || edges[i].when == "PARTIAL_SUCCESS" {
				return true
			}
		}
	}
	return false
}
func validOut(n Object, labels []string) bool {
	typ := str(n, "type")
	want := flowsteps.Outlets(typ)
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
		cases := list(v, "cases")
		if cases == nil {
			return false
		}
		for i := range cases {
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
	var err, outletError error
	issue := func(id, reason string, edge Object) error {
		return &Issue{Flow: s.start, Node: id, Edge: edge, Message: fmt.Sprintf("「%s」 → 「%s」 · %s", str(g.nodes[s.start], "name"), str(g.nodes[id], "name"), reason)}
	}
	visited := walk(s.start, func(id string) []string {
		if err != nil {
			return nil
		}
		node := g.nodes[id]
		nodes = append(nodes, node)
		var next, labels []string
		for _, n := range s.allowed[id] {
			e := g.edges[n]
			if !s.included[n] {
				if dynamic(node, g.out[id], g.edges) || s.selection[id] || !owners[n] {
					err = issue(id, "通往「"+str(g.nodes[e.to], "name")+"」的出线无法到达已配对的结束节点。路径必须全部到达对应结束，请检查连线或配置执行流范围", e.data)
					return nil
				}
				continue
			}
			edges = append(edges, e.data)
			labels = append(labels, e.when)
			incoming[e.to]++
			next = append(next, e.to)
		}
		if id != s.end && (node["type"] == "END" || len(next) == 0) {
			err = issue(id, "路径必须全部到达已配对的结束节点，请检查连线", nil)
			return nil
		}
		// A dead path takes precedence over an invalid outlet count. Remember
		// the first outlet diagnostic without overwriting the offending edge.
		if outletError == nil && !validOut(node, labels) {
			seen := map[string]bool{}
			var duplicate Object
			for _, index := range s.allowed[id] {
				e := g.edges[index]
				if !s.included[index] || e.when == "" {
					continue
				}
				if seen[e.when] {
					duplicate = e.data
					break
				}
				seen[e.when] = true
			}
			outletError = &Issue{Flow: s.start, Node: id, Edge: duplicate, Message: "节点「" + str(node, "name") + "」的连线不完整。检查入口与出口，每个条件或发布结果出口须连接一条线"}
		}
		adj[id] = next
		return next
	})
	if err != nil {
		return nil, err
	}
	if !visited[s.end] {
		return nil, &Issue{Message: "「" + str(g.nodes[s.start], "name") + "」没有通往所选结束节点的路径"}
	}
	for id := range s.selection {
		if !visited[id] {
			return nil, &Issue{Flow: s.start, Node: id, Field: "edgeSelections", Message: "固定选线不在有效路径中"}
		}
	}
	if outletError != nil {
		return nil, outletError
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
		return nil, &Issue{Flow: s.start, Message: "「" + str(g.nodes[s.start], "name") + "」 · 执行流包含环、断开的节点或无法到达的结束节点"}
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
	taken := map[string]bool{}
	for _, k := range []string{"nodes", "templates", "edges", "endpoints"} {
		if values, ok := canvas[k].([]any); !ok || values == nil {
			return nil, &Issue{Field: k, Message: "画布集合无效"}
		}
	}
	if len(list(canvas, "nodes")) > 500 || len(list(canvas, "templates")) > 100 || len(list(canvas, "edges")) > 1500 || len(list(canvas, "endpoints")) > 50 {
		return nil, &Issue{Message: "执行图超出大小限制"}
	}
	assignReferences(canvas)
	for _, k := range []string{"nodes", "templates"} {
		for _, raw := range list(canvas, k) {
			n, _ := raw.(Object)
			id := str(n, "id")
			if id == "" || taken[id] {
				return nil, &Issue{Node: id, Message: "画布节点和功能节点库中的 ID 必须唯一"}
			}
			taken[id] = true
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
		return nil, &Issue{Message: "每张图须包含 1 到 50 个执行流"}
	}
	return Object{"canvas": canvas, "flows": flows}, nil
}
