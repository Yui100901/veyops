package control

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"strconv"
	"time"
)

// A project with trigger rules still delegates its publish transaction to the
// trigger owner: following a rule and installing the version must commit together.
func (q *request) commitGraph(restore bool) (any, error) {
	body, e := q.body("expectedRevision")
	if e != nil {
		return nil, e
	}
	version := 0
	if restore {
		version, e = strconv.Atoi(chi.URLParam(q.Request, "version"))
		if e != nil || version < 1 {
			return nil, reject(400, "版本无效")
		}
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		result, e := q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", q.graphProject())
		if e != nil {
			return nil, e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, reject(404, "项目执行图不存在")
		}
		row, e := q.graphRow()
		if e != nil {
			return nil, e
		}
		if e = checkGraphRevision(row, body); e != nil {
			return nil, e
		}
		if !restore {
			var existing int
			e = q.row("select version from execution_graph_versions where graph_id=? and source_revision=? and operation_plan_version_id is null", row["id"], row["revision"]).Scan(&existing)
			if e == nil {
				return presentDraft(row)
			}
			if !errors.Is(e, sql.ErrNoRows) {
				return nil, e
			}
			var rules int
			if e = q.row("select count(*) from execution_graph_triggers where project_id=?", q.graphProject()).Scan(&rules); e != nil {
				return nil, e
			}
			if rules > 0 {
				if q.api.SharedGraph == nil {
					return nil, reject(503, "触发器发布服务暂不可用")
				}
				return graphInvocation{q.raw}, nil
			}
		}
		ctx, stop := context.WithTimeout(q.Context(), 10*time.Second)
		defer stop()
		path := "_publication-fields"
		if restore {
			path = "versions/" + strconv.Itoa(version) + "/_restore-fields"
		}
		candidate, e := q.graphCall(ctx, path, q.raw)
		if e != nil {
			return nil, e
		}
		definition, e := graphdraft.Compile(obj(candidate["canvas"]), true)
		if e != nil {
			return nil, graphIssue(e)
		}
		stamp := now()
		fields := object{"projectId": q.graphProject(), "revision": row["revision"]}
		if restore {
			row["revision"] = row["revision"].(int64) + 1
			row["draft_json"] = encode(definition)
			_, e = q.exec("update execution_graphs set draft_json=?,revision=?,updated_at=? where id=?", row["draft_json"], row["revision"], stamp, row["id"])
			if e != nil {
				return nil, e
			}
			fields["revision"] = row["revision"]
			fields["version"] = version
			e = q.audit("execution_graph.restore", "execution_graph", row["id"], fields)
		} else {
			previous, _ := row["publishedVersion"].(int64)
			next := previous + 1
			_, e = q.exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,?,?)", uuid.NewString(), row["id"], next, row["revision"], encode(definition), stamp, q.user.ID)
			if e != nil {
				return nil, e
			}
			if _, e = q.exec("update execution_graphs set published_version=?,updated_at=? where id=?", next, stamp, row["id"]); e != nil {
				return nil, e
			}
			row["publishedVersion"] = next
			fields["version"] = next
			e = q.audit("execution_graph.publish", "execution_graph", row["id"], fields)
		}
		if e != nil {
			return nil, e
		}
		return presentDraft(row)
	})
}
