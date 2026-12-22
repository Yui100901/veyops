package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"io"
	"net/http"
	"reflect"
	"strconv"
)

const graphPrefix = "projects/{project}/execution-graph"

func (q *request) graphProject() string { return chi.URLParam(q.Request, "project") }
func (q *request) graphRow() (object, error) {
	return q.graphRowFor(q.graphProject())
}
func (q *request) graphRowFor(id string) (object, error) {
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "项目 ID 无效")
	}
	rows, e := q.rows(`select g.id,g.project_id as "projectId",g.revision,g.published_version as "publishedVersion",g.draft_json from execution_graphs g join projects p on p.id=g.project_id where p.id=? and p.id<>? and p.deleted_at is null`, id, systemProject)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "项目执行图不存在")
	}
	return rows[0], nil
}
func unmarshalGraph(s string) (object, error) {
	var def object
	e := json.Unmarshal([]byte(s), &def)
	return def, e
}
func presentDraft(row object) (object, error) {
	def, e := unmarshalGraph(field(row, "draft_json"))
	if e != nil {
		return nil, e
	}
	if graphdraft.PresentStored(def) {
		row["draftReviewRequired"] = true
	}
	delete(row, "draft_json")
	row["draft"] = def
	if row["publishedVersion"] == nil && graphdraft.FirstRelease(def) {
		row["firstReleaseAvailable"] = true
	}
	return row, nil
}
func (q *request) graphVersion(row object, include bool) (any, error) {
	query := `select version,source_revision as "sourceRevision",created_at as "createdAt",created_by as "createdBy",retired_at as "retiredAt"`
	if include {
		query += ",definition_json"
	}
	query += " from execution_graph_versions where graph_id=? and operation_plan_version_id is null"
	args := []any{row["id"]}
	if include {
		v, e := strconv.Atoi(chi.URLParam(q.Request, "version"))
		if e != nil || v <= 0 {
			return nil, reject(400, "版本无效")
		}
		query += " and version=?"
		args = append(args, v)
	}
	rows, e := q.rows(query+" order by version desc", args...)
	if e != nil {
		return nil, e
	}
	if !include {
		return rows, nil
	}
	if len(rows) == 0 {
		return nil, reject(404, "执行图版本不存在")
	}
	r := rows[0]
	r["definition"], e = unmarshalGraph(field(r, "definition_json"))
	delete(r, "definition_json")
	return r, e
}
func (q *request) graphCall(ctx context.Context, path string, body []byte) (object, error) {
	g := q.api.SharedGraph
	if g == nil || g.Origin == nil {
		return nil, reject(503, "执行图字段服务暂不可用")
	}
	u := g.Origin.JoinPath(prefix, "projects", q.graphProject(), "execution-graph", path)
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, reject(502, "执行图服务连接失败")
	}
	defer res.Body.Close()
	var envelope struct {
		Data  object
		Error struct {
			Message   string
			Details   object
			PlanIssue object
		}
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 12<<20)).Decode(&envelope); e != nil {
		return nil, reject(502, "执行图服务响应无效")
	}
	if res.StatusCode/100 != 2 {
		p := &problem{status: res.StatusCode, message: envelope.Error.Message, details: envelope.Error.Details, planIssue: envelope.Error.PlanIssue}
		return nil, p
	}
	if envelope.Data == nil {
		return nil, reject(502, "执行图服务响应无效")
	}
	return envelope.Data, nil
}
func graphIssue(err error) error {
	var i *graphdraft.Issue
	if errors.As(err, &i) {
		return &problem{status: 400, message: i.Message, planIssue: object{"code": "CONFIGURATION", "flowId": i.Flow, "nodeId": i.Node, "fieldId": i.Field, "message": i.Message}}
	}
	return err
}
func checkGraphRevision(row, body object) error {
	rev, ok := body["expectedRevision"].(float64)
	if !ok || rev < 1 || rev > 2147483647 || float64(int64(rev)) != rev {
		return reject(400, "请输入有效的草稿修订号")
	}
	if row["revision"] != int64(rev) {
		return &problem{status: 409, message: "草稿已被其他操作更新，请刷新后核对修改", details: object{"currentRevision": row["revision"]}}
	}
	return nil
}
func (q *request) saveGraph() (any, error) {
	b, e := q.body("definition", "expectedRevision", "applyPositionOnly")
	if e != nil {
		return nil, e
	}
	layout, ok := b["applyPositionOnly"].(bool)
	if !ok && b["applyPositionOnly"] != nil {
		return nil, reject(400, "布局选项无效")
	}
	row, e := q.graphRow()
	if e != nil {
		return nil, e
	}
	if e = checkGraphRevision(row, b); e != nil {
		return nil, e
	}
	// Validate DTOs and secret fields before opening the writer transaction.
	canvas, e := nativeDraftCanvas(b)
	if e != nil {
		return nil, e
	}
	if issues := q.stepIssues(canvas, false); len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	def, e := graphdraft.Compile(canvas, false)
	if e != nil {
		return nil, graphIssue(e)
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if layout {
			if e := q.graphLock(); e != nil {
				return nil, e
			}
		}
		result, e := q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", q.graphProject())
		if e != nil {
			return nil, e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, reject(404, "项目不存在")
		}
		row, e := q.graphRow()
		if e != nil {
			return nil, e
		}
		if e = checkGraphRevision(row, b); e != nil {
			return nil, e
		}
		old, e := unmarshalGraph(field(row, "draft_json"))
		if e != nil {
			return nil, e
		}
		if issues := q.stepIssues(obj(old["canvas"]), false); len(issues) > 0 {
			return nil, graphCandidateRejected(issues[0])
		}
		changed := !layout || !reflect.DeepEqual(old, def)
		if changed {
			row["revision"] = row["revision"].(int64) + 1
			row["draft_json"] = encode(def)
			if _, e = q.exec("update execution_graphs set revision=?,draft_json=?,updated_at=? where id=?", row["revision"], row["draft_json"], now(), row["id"]); e != nil {
				return nil, e
			}
		}
		fields := object{"projectId": q.graphProject(), "revision": row["revision"]}
		if layout && row["publishedVersion"] != nil {
			var s string
			if e = q.row("select definition_json from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", row["id"], row["publishedVersion"]).Scan(&s); e != nil {
				return nil, e
			}
			pub, e := unmarshalGraph(s)
			if e != nil {
				return nil, e
			}
			if graphdraft.ApplyPositions(pub, def) {
				if _, e = q.exec("update execution_graph_versions set definition_json=?,source_revision=? where graph_id=? and version=?", encode(pub), row["revision"], row["id"], row["publishedVersion"]); e != nil {
					return nil, e
				}
				fields["layoutUpdatedVersion"] = row["publishedVersion"]
				row["layoutUpdatedVersion"] = row["publishedVersion"]
				changed = true
			}
		}
		if changed {
			if e = q.audit("execution_graph.save", "execution_graph", row["id"], fields); e != nil {
				return nil, e
			}
		}
		return presentDraft(row)
	})
}
func (q *request) expandGraph() (any, error) {
	if _, e := q.graphRow(); e != nil {
		return nil, e
	}
	if err := q.checkDeliveryTemplate(); err != nil {
		return nil, err
	}
	b, e := q.body("templateId", "artifactType", "artifactDefinitionId", "model")
	if e != nil {
		return nil, e
	}
	if v, ok := b["model"]; ok && v != "FLOW_V2" {
		return nil, reject(400, "请选择有效的执行流定义")
	}
	kind := "DIRECTORY"
	if _, ok := b["artifactType"]; ok {
		kind = field(b, "artifactType")
	}
	id := field(b, "artifactDefinitionId")
	if _, ok := b["artifactDefinitionId"]; ok {
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "无效产物定义")
		}
		var k string
		e = q.row("select kind from project_artifact_definitions where project_id=? and id=?", q.graphProject(), id).Scan(&k)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "产物定义不存在")
		}
		if e != nil {
			return nil, e
		}
		if k != kind {
			return nil, reject(400, "产物定义的类型与模板交付类型不一致")
		}
	}
	out, e := graphdraft.Template(field(b, "templateId"), kind, id)
	if issues := q.stepIssues(obj(out["canvas"]), false); e == nil && len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	return out, graphIssue(e)
}
func (a *API) graphDraftRoutes(r chi.Router) {
	a.builtinTemplateRoutes(r)
	a.customTemplateRoutes(r)
	if a.SharedGraph == nil {
		a.eventRuleRoutes(r)
	}
	a.route(r, "GET", "delivery-flows", 200, signed, (*request).deliveryFlowCatalog)
	a.route(r, "GET", graphPrefix+"/triggers", 200, signed, signedSnapshot((*request).graphTriggers))
	if a.SharedGraph == nil {
		a.direct(r, "POST", graphPrefix+"/triggers/preflight", 200, admin, readSnapshot(admin, (*request).preflightTrigger))
		a.route(r, "POST", graphPrefix+"/triggers", 201, admin, (*request).saveTrigger)
		a.route(r, "PATCH", graphPrefix+"/triggers/{trigger}", 200, admin, (*request).saveTrigger)
		a.direct(r, "POST", graphPrefix+"/triggers/{trigger}/invoke", 202, operator, (*request).invokeTrigger)
		a.direct(r, "POST", "graph-webhooks/{trigger}", 202, public, func(q *request) (any, error) { return q.receiveGraphWebhook(false) })
		a.direct(r, "POST", "graph-webhooks/{trigger}/test", 202, public, func(q *request) (any, error) { return q.receiveGraphWebhook(true) })
	}
	a.route(r, "POST", graphPrefix+"/triggers/{trigger}/rotate-secret", 201, admin, (*request).rotateGraphSecret)
	a.route(r, "GET", graphPrefix+"/triggers/{trigger}/events", 200, signed, (*request).graphTriggerHistory)
	a.route(r, "GET", graphPrefix+"/legacy-pipelines/{pipeline}/trigger-history", 200, signed, (*request).pipelineTriggerArchive)
	a.direct(r, "DELETE", graphPrefix+"/runs/{run}", 200, operator, (*request).archiveGraphRun)
	a.route(r, "GET", graphPrefix+"/runs/{run}/nodes/{node}/logs", 200, signed, (*request).graphNodeLogs)
	a.route(r, "GET", graphPrefix+"/runs", 200, signed, (*request).graphRunHistory)
	a.direct(r, "POST", graphPrefix+"/runs/{run}/nodes/{node}/targets/{server}/inspect-release", 201, operator, (*request).inspectGraphRelease)
	a.route(r, "GET", graphPrefix+"/batches/{batch}", 200, signed, (*request).graphReleaseBatch)
	a.direct(r, "GET", graphPrefix, 200, signed, func(q *request) (any, error) {
		row, e := q.graphRow()
		if e != nil {
			return nil, e
		}
		return presentDraft(row)
	})
	a.direct(r, "GET", graphPrefix+"/catalog", 200, signed, (*request).graphStepCatalog)
	for _, detail := range []bool{false, true} {
		path := "/versions"
		if detail {
			path += "/{version}"
		}
		a.direct(r, "GET", graphPrefix+path, 200, signed, func(q *request) (any, error) {
			row, e := q.graphRow()
			if e != nil {
				return nil, e
			}
			return q.graphVersion(row, detail)
		})
	}
	a.direct(r, "PUT", graphPrefix+"/draft", 200, operator, func(q *request) (any, error) { return q.saveGraph() })
	a.route(r, "POST", graphPrefix+"/draft/first-release", 201, operator, (*request).firstGraphRelease)
	a.direct(r, "POST", graphPrefix+"/draft/templates/expand", 201, operator, func(q *request) (any, error) { return q.expandGraph() })
	a.graphFieldRoutes(r)
	a.direct(r, "POST", graphPrefix+"/publication-impact", 201, operator, readSnapshot(operator, (*request).graphPublicationImpact))
	a.direct(r, "POST", graphPrefix+"/publish", 201, operator, func(q *request) (any, error) { return q.commitGraph(false) })
	a.route(r, "POST", graphPrefix+"/versions/{version}/retire", 201, operator, (*request).retireGraphVersion)
	a.direct(r, "POST", graphPrefix+"/versions/{version}/restore", 201, operator, func(q *request) (any, error) { return q.commitGraph(true) })
	a.graphValidationRoutes(r)
	a.graphPreviewRoutes(r)
}
