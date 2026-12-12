package control

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/Yui100901/veyops/internal/graphdraft"
)

// SharedPlanGraph serves the remaining mixed-mode runtime operations. Plan
// compilation and storage are local even when a Nest upstream is configured.
type SharedPlanGraph struct {
	Origin *url.URL
	Proxy  http.Handler
}
type graphInvocation struct{ body []byte }

func (q *request) compileSharedPlan() (any, error) {
	d, err := q.planDefinition()
	if err != nil {
		return nil, err
	}
	if d["canvas"] == nil {
		return nil, reject(400, "请选择公共执行图")
	}
	return object{"entryStartId": d["entryStartId"]}, nil
}

func compilePlanCanvas(plan object) (string, error) {
	flow, err := selectedPlanFlow(plan)
	return field(flow, "id"), err
}

func selectedPlanFlow(plan object) (object, error) {
	canvas := obj(plan["canvas"])
	if canvas["model"] != "FLOW_V2" {
		return nil, reject(400, "请选择项目执行图格式")
	}
	if plan["entryStartId"] != nil && !planID.MatchString(field(plan, "entryStartId")) {
		return nil, reject(400, "entryStartId must match /^[a-zA-Z0-9_-]{1,64}$/ regular expression")
	}

	// Do not persist generated references or the derived runtime nodes into
	// immutable plan versions. The editor expects the authored canvas.
	normalized, err := graphdraft.DraftFields(object{"canvas": canvas})
	if err != nil {
		return nil, reject(400, err.Error())
	}
	compiled, err := graphdraft.CompilePublication(normalized)
	if err != nil {
		return nil, reject(400, err.Error())
	}
	flows := items(compiled["flows"])
	if len(flows) == 0 {
		return nil, reject(400, "请选择运维方案的开始节点")
	}
	entry := field(plan, "entryStartId")
	if entry == "" {
		entry = field(obj(flows[0]), "id")
	}
	selected := findObject(flows, "id", entry)
	if selected == nil {
		return nil, reject(400, "请选择运维方案的开始节点")
	}
	// All selectable flows share a single project. Choosing an unrelated
	// entry must not hide a project-specific resource in another flow.
	if plan["projectId"] == nil {
		for _, flow := range flows {
			for _, node := range items(at(flow, "nodes")) {
				if planStartNeedsProject(obj(at(node, "start"))) {
					return nil, reject(400, "使用仓库、变量集或项目服务执行时，请选择所属项目")
				}
			}
		}
	}
	return selected, nil
}

func planStartNeedsProject(start object) bool {
	if at(start, "release", "serviceId") != nil || at(start, "release", "artifactId") != nil ||
		slices.ContainsFunc(items(start["sources"]), func(source any) bool { return at(source, "repositoryId") != nil }) {
		return true
	}
	if start["environmentEntries"] == nil {
		return start["environmentSetId"] != nil
	}
	return findObject(items(start["environmentEntries"]), "kind", "SET") != nil
}

func (g graphInvocation) serve(w http.ResponseWriter, q *request) {
	req := q.Request.Clone(q.Context())
	req.Body = io.NopCloser(bytes.NewReader(g.body))
	req.ContentLength = int64(len(g.body))
	req.Header.Del("Content-Length")
	q.api.SharedGraph.Proxy.ServeHTTP(w, req)
}
