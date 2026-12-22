package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const flowSubscriptionPrefix = "flow-notice:subscriptions:"

// Separate from legacy task subscriptions: these choices must never cause
// the mail producer to enqueue delivery of a graph result.
type flowSubscription struct {
	Project string `json:"projectId"`
	Flow    string `json:"flowId,omitempty"`
	Mode    string `json:"mode"`
	Since   int64  `json:"since"`
}

func (q *request) flowSubscriptions() ([]flowSubscription, error) {
	var raw string
	err := q.row("select value_json from system_settings where key=?", flowSubscriptionPrefix+q.user.ID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var settings []flowSubscription
	if err = json.Unmarshal([]byte(raw), &settings); err != nil {
		return nil, err
	}
	return settings, nil
}

// A user can subscribe to an entry but only receive the individual runs
// they can actually see. Do not expose parameter or artifact definitions.
func (q *request) flowNoticePreferences() (any, error) {
	if q.Method == "PUT" {
		if err := q.lockNoticePreferences(); err != nil {
			return nil, err
		}
	}
	scope, err := q.resourceScopeFor(q.user.ID)
	if err != nil {
		return nil, err
	}
	catalog, err := q.resourceCatalog(scope)
	if err != nil {
		return nil, err
	}
	projects := []object{}
	allowed := map[[2]string]bool{}
	for _, p := range catalog.Projects {
		if len(p.Flows) == 0 {
			continue
		}
		flows := []object{}
		for _, flow := range p.Flows {
			flows = append(flows, object{"id": flow.ID, "name": teamHistoryLabel(flow.Name)})
			allowed[[2]string{p.ID, flow.ID}] = true
		}
		allowed[[2]string{p.ID, ""}] = true
		projects = append(projects, object{"id": p.ID, "name": teamHistoryLabel(p.Name), "flows": flows})
	}
	existing, err := q.flowSubscriptions()
	if err != nil {
		return nil, err
	}
	current := map[[2]string]flowSubscription{}
	list := []flowSubscription{}
	for _, s := range existing {
		key := [2]string{s.Project, s.Flow}
		if allowed[key] {
			current[key] = s
			list = append(list, s)
		}
	}
	if q.Method == "PUT" {
		body, err := q.body("subscriptions")
		if err != nil {
			return nil, err
		}
		values, ok := body["subscriptions"].([]any)
		if !ok || len(values) > 300 {
			return nil, reject(400, "请提交不超过 300 项执行链订阅")
		}
		list = []flowSubscription{}
		seen := map[[2]string]bool{}
		stamp := now()
		for _, raw := range values {
			row := obj(raw)
			key := [2]string{field(row, "projectId"), field(row, "flowId")}
			mode := field(row, "mode")
			if !known(row, "projectId", "flowId", "mode") || !allowed[key] || seen[key] || !slices.Contains([]string{"FAILURE", "RECOVERY", "ALL"}, mode) {
				return nil, reject(400, "订阅项目、入口或提醒方式无效，或存在重复项")
			}
			// Supplying an invalid entry must not widen to the project.
			if v, present := row["flowId"]; present && v != key[1] {
				return nil, reject(400, "订阅入口无效")
			}
			seen[key] = true
			s := flowSubscription{key[0], key[1], mode, stamp}
			if old := current[key]; old.Mode == mode {
				s.Since = old.Since
			}
			list = append(list, s)
		}
		key := flowSubscriptionPrefix + q.user.ID
		if len(list) == 0 {
			_, err = q.exec("delete from system_settings where key=?", key)
		} else {
			_, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at", key, encode(list), stamp)
		}
		if err != nil {
			return nil, err
		}
		if err = q.audit("notification.flows.update", "user", q.user.ID, object{"count": len(list)}); err != nil {
			return nil, err
		}
	}
	return object{"projects": projects, "subscriptions": list}, nil
}

func matchingFlowSubscription(list []flowSubscription, project, flow string) flowSubscription {
	var fallback flowSubscription
	for _, s := range list {
		if s.Project != project {
			continue
		}
		if s.Flow == flow {
			return s
		}
		if s.Flow == "" {
			fallback = s
		}
	}
	return fallback
}
