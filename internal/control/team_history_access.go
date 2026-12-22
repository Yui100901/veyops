package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (a *API) resourceHistoryRoutes(r chi.Router) {
	for _, path := range []string{"access/history", "access/history/{id}"} {
		a.route(r, "GET", path, 200, signed, signedSnapshot((*request).teamHistoryPage))
	}
}

// The same entitlement filter is used for listing, direct reads and links.
// Apply it before counting or pagination. JSON table functions keep the
// parameter count bounded even for accounts with hundreds of grants.
type teamHistoryAccess struct {
	actor    string
	scope    resourceScope
	catalog  resourceCatalog
	reviewed []string
}

func (q *request) teamHistoryAccess() (teamHistoryAccess, error) {
	a := teamHistoryAccess{actor: q.user.ID, reviewed: []string{}}
	var err error
	a.scope, err = q.resourceScopeFor(a.actor)
	if err != nil {
		return a, err
	}
	a.catalog, err = q.resourceCatalog(a.scope)
	if err != nil {
		return a, err
	}
	a.scope = a.catalog.effectiveScope(a.scope, q.user.Role)
	if !a.scope.Restricted {
		return a, nil
	}
	// A decision grants access to that run only, never all executions of
	// that entry. Resource membership is still checked below.
	projection := "json_remove(value_json,'$.sealedInput')"
	if q.api.Database.Dialect == "postgres" {
		projection = "(value_json::jsonb - 'sealedInput')::text"
	}
	rows, err := q.rows("select key,"+projection+" as receipt from system_settings where key like ?", releaseRequestPrefix+"%")
	if err != nil {
		return a, err
	}
	for _, row := range rows {
		var r releaseRequest
		if json.Unmarshal([]byte(field(row, "receipt")), &r) != nil || row["key"] != releaseRequestPrefix+r.ID {
			return a, reject(409, "发布申请记录无效")
		}
		if r.Status == "EXECUTED" && r.ReviewerID == a.actor && r.visibleIn(a.scope, a.catalog) && buildFilterID(r.RunID) {
			a.reviewed = append(a.reviewed, r.RunID)
		}
	}
	return a, nil
}

func (q *request) teamHistoryValue(path string) string {
	// All paths are constant, never supplied by a client.
	if q.api.Database.Dialect == "postgres" {
		return "(r.inputs_json::jsonb#>>'{" + strings.ReplaceAll(path, ".", ",") + "}')"
	}
	return "json_extract(r.inputs_json,'$." + path + "')"
}
func (q *request) teamHistoryFilter(a teamHistoryAccess, envID string) (string, []any) {
	if !a.scope.Restricted && envID == "" {
		return "1=1", nil
	}
	grants := []object{}
	for _, env := range a.catalog.Environments {
		if envID != "" && env.ID != envID {
			continue
		}
		full := !a.scope.Restricted || slices.Contains(a.scope.HistoryEnvironmentIDs, env.ID)
		grants = append(grants, object{"id": env.ID, "project": env.ProjectID, "flows": env.FlowIDs, "servers": env.ServerIDs, "all": full})
	}
	if len(grants) == 0 {
		return "1=0", nil
	}
	// Explicit environment bindings never fall through to another grant.
	// Native builds without a binding must match an authorized project,
	// published entry and physical target and need independent history access.
	tagged := "coalesce(" + q.teamHistoryValue("resourceEnvironmentId") + ",'')"
	actor := "(r.created_by=? or r.id in (" + q.listParam() + "))"
	filter := `exists(select 1 from json_each(?) h where json_extract(h.value,'$.project')=r.project_id
 and r.flow_id in (select value from json_each(h.value,'$.flows'))
 and r.execution_server_id in (select value from json_each(h.value,'$.servers'))
 and ((` + tagged + `=json_extract(h.value,'$.id') and ` + actor + `)
 or (json_extract(h.value,'$.all')=1 and ` + tagged + ` in ('',json_extract(h.value,'$.id')))))`
	if q.api.Database.Dialect == "postgres" {
		filter = `exists(select 1 from jsonb_array_elements(cast(? as jsonb)) h where h.value->>'project'=r.project_id
  and r.flow_id in (select jsonb_array_elements_text(h.value->'flows'))
  and r.execution_server_id in (select jsonb_array_elements_text(h.value->'servers'))
  and ((` + tagged + `=h.value->>'id' and ` + actor + `)
  or (h.value->>'all'='true' and ` + tagged + ` in ('',h.value->>'id'))))`
	}
	return filter, []any{encode(grants), a.actor, encode(a.reviewed)}
}
