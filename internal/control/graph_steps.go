package control

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphdraft"
)

func (q *request) graphStepCatalog() (any, error) {
	if _, err := q.graphRow(); err != nil {
		return nil, err
	}
	var catalog object
	if err := json.Unmarshal(graphdraft.Catalog, &catalog); err != nil {
		return nil, err
	}
	ws, err := q.workspaceState(q.graphProject())
	if err != nil {
		return nil, err
	}
	catalog["steps"] = flowsteps.Catalog(func(module string) bool { return q.api.Plan.Has(module) && (module != "delivery" || ws.Delivery) })
	if !ws.Delivery {
		catalog["flowTemplates"] = []object{}
	}
	catalog["eventFields"] = flowsteps.EventFields
	if set, e := q.sceneSet(q.graphProject(), ""); e != nil {
		return nil, e
	} else if len(set.Roles) > 0 {
		catalog["sceneRoles"] = set.Roles
		list := []object{}
		for _, inst := range set.Instances {
			if slices.Contains(inst.Users, q.user.ID) {
				list = append(list, object{"id": inst.ID, "name": inst.Name, "revision": inst.Revision})
			}
		}
		slices.SortFunc(list, func(a, b object) int { return strings.Compare(field(a, "id"), field(b, "id")) })
		catalog["scenes"] = list
	}
	ordinary, err := q.rows("select key from project_variables where project_id=? and is_secret=0 and credential_id is null order by key", q.graphProject())
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for _, r := range ordinary {
		if k := field(r, "key"); flowsteps.PublicKey(k) {
			keys = append(keys, k)
		}
	}
	catalog["projectFields"] = keys
	if catalog["operations"], err = q.operationCatalog(q.graphProject(), true); err != nil {
		return nil, err
	}
	if catalog["queryGrants"], err = q.queryCatalog(q.graphProject()); err != nil {
		return nil, err
	}
	if catalog["actionGrants"], err = q.actionCatalog(q.graphProject()); err != nil {
		return nil, err
	}
	return catalog, nil
}

// On edit/publication check the whole canvas, including reusable nodes. On
// launch only the selected compiled flow is in scope. Historical definitions
// and disabled modules remain readable and are never rewritten here.
func (q *request) stepIssues(scope object, launch bool) []object {
	var issues []object
	for _, group := range []string{"nodes", "templates"} {
		for _, raw := range items(scope[group]) {
			n := obj(raw)
			step, reason := flowsteps.Resolve(n, q.api.Plan.Has)
			fieldID := "stepVersion"
			if reason == "" && step.Type == "ITERATE" && n["iteration"] != nil {
				_, reason = flowsteps.Probe(obj(n["iteration"]), q.api.Plan.Has)
				fieldID = "iteration"
			}
			if reason == "" && step.Type == "RESOURCE_ACTION" && n["resourceAction"] != nil {
				if _, e := parseRoleIntent(obj(n["resourceAction"])); e != nil {
					reason = e.Error()
					fieldID = "resourceAction"
				}
			}
			if reason == "" && launch {
				if step.Historical {
					reason = "请移除旧受管发布节点，使用命令节点设置部署和检查"
				} else if msg := step.CheckSettings(n, true); msg != "" {
					reason = msg
					fieldID = "settings"
				}
			}
			if reason != "" {
				issue := object{"fieldSection": "execution", "fieldId": fieldID, "nodeId": n["id"], "severity": "ERROR", "message": fmt.Sprintf("「%s」 · %s", n["name"], reason)}
				if scope["id"] != nil {
					issue["flowId"] = scope["id"]
				}
				issues = append(issues, issue)
			}
		}
	}
	return issues
}
