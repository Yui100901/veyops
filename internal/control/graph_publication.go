package control

import (
	"database/sql"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"strconv"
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
			if e = q.row("select count(*) from execution_graph_triggers where project_id=? and enabled=1", q.graphProject()).Scan(&rules); e != nil {
				return nil, e
			}
			if rules > 0 {
				if q.api.SharedGraph == nil {
					return nil, reject(409, "已启用的触发器需要联动校验，请通过原触发器服务发布")
				}
				return graphInvocation{q.raw}, nil
			}
		}
		definition, e := q.nativeGraphCandidate(row, version, true)
		if e != nil {
			return nil, e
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
			if e = q.followDraftTriggers(definition, next); e != nil {
				return nil, e
			}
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

// Disabled draft rules follow their flow's new version unless explicitly
// pinned. A removed entry, enabled rule or in-flight event must never move here.
func (q *request) followDraftTriggers(definition object, version int64) error {
	rules, err := q.rows("select id, flow_id, config_json from execution_graph_triggers where project_id=? and enabled=0", q.graphProject())
	if err != nil {
		return err
	}
	flows := graphFlows(definition)
	for _, rule := range rules {
		if flows[field(rule, "flow_id")] == nil {
			continue
		}
		conf, err := parseObject(rule["config_json"])
		if err != nil {
			return err
		}
		if conf == nil {
			return reject(409, "触发器配置无效，请先核对触发器")
		}
		if conf["followLatest"] == false {
			continue
		}
		conf["unpublished"] = false
		r, err := q.exec("update execution_graph_triggers set version=?,config_json=? where id=? and enabled=0 and config_json=?", version, encode(conf), rule["id"], rule["config_json"])
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return reject(409, "发布预检后触发器已变化，请重新校验后发布")
		}
	}
	return nil
}
