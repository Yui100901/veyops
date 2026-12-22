package control

import (
	"github.com/Yui100901/veyops/internal/catalog"
	"net/url"
	"slices"
	"strings"
)

// Extend the existing ranked search without changing /search for old clients.
// Apply visibility before ranking, limits, counts or relationship traversal.
func (q *request) resourceSearch() (any, error) {
	values, err := url.ParseQuery(q.URL.RawQuery)
	if err != nil {
		return nil, reject(400, "查询参数无效")
	}
	for k, v := range values {
		if len(v) != 1 || (k != "kind" && k != "q") {
			return nil, reject(400, "资源查询参数无效")
		}
	}
	term, kind := strings.TrimSpace(values.Get("q")), values.Get("kind")
	if !validText(term, 1, 160) || strings.ContainsRune(term, 0) {
		return nil, reject(400, "请输入 1 至 160 个字符的关键词")
	}
	extra := kind == "GATEWAY" || kind == "CONTAINER"
	if kind != "" && !extra && !slices.Contains(catalog.Kinds, kind) {
		return nil, reject(400, "未知资源类型")
	}
	rows := []catalog.Row{}
	more := false
	if !extra {
		reader := catalog.Reader{Store: q.api.Database}
		old, e := reader.SearchEnabled(q.Context(), term, kind, q.api.Plan.Resource)
		if e != nil {
			return nil, e
		}
		rows = append(rows, old["items"].([]catalog.Row)...)
		more = old["hasMore"] == true
		for _, hit := range rows {
			ref := newResourceRef(field(hit, "kind"), field(hit, "id"))
			if supportedRef(ref.Kind) {
				hit["ref"] = ref
			}
		}
	}
	for _, k := range []string{"GATEWAY", "CONTAINER"} {
		if kind != "" && kind != k || !q.api.Plan.Resource(k) || k == "GATEWAY" && q.user.Role != "ADMIN" {
			continue
		}
		query := "select id,name,status as state from node_gateways"
		if k == "CONTAINER" {
			query = q.containerProjection()
		}
		escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(term))
		needle := "%" + escaped + "%"
		matches, e := q.rows("select * from ("+query+") hit where lower(name) like ? escape '!' or lower(id) like ? escape '!' order by name,id limit 31", needle, needle)
		if e != nil {
			return nil, e
		}
		for _, m := range matches {
			id := field(m, "id")
			href := "#/nodes?tab=gateways&gatewayId=" + url.QueryEscape(id)
			if k == "CONTAINER" {
				href = "#/service-management/" + url.PathEscape(field(m, "monitor_id")) + "?panel=instances&locationId=" + url.QueryEscape(field(m, "location_id"))
			}
			rows = append(rows, catalog.Row{"id": id, "kind": k, "name": m["name"], "identifier": id, "ref": newResourceRef(k, id), "href": href})
		}
	}
	return object{"items": rows[:min(30, len(rows))], "hasMore": more || len(rows) > 30}, nil
}
