package catalog

import (
	"context"
	"net/url"
	"strings"
)

func (s Reader) paged(ctx context.Context, base string, args []any, order string, f url.Values, defaultSize int) (Row, error) {
	var total int
	if err := s.QueryRowContext(ctx, "select count(*) from ("+base+") counted", args...).Scan(&total); err != nil {
		return nil, err
	}
	p, n := page(total, f, defaultSize)
	rows, err := s.query(ctx, base+" order by "+order+" limit "+str(n)+" offset "+str((p-1)*n), args...)
	return Row{"items": rows, "page": p, "pageSize": n, "total": total}, err
}
func (s Reader) Services(ctx context.Context, f url.Values, actor string) (Row, error) {
	q := `select s.id,s.name,p.id as "projectId",p.name as "projectName",p.tags_json as tags,f.user_id as favorite` + services + `left join service_portal_favorites f on f.service_id=s.id and f.user_id=@actor where ` + activeServices
	names := []string{"actor"}
	args := []any{actor}
	if f.Get("favorites") == "true" {
		q += " and f.user_id is not null"
	}
	if id := f.Get("projectId"); id != "" {
		q += " and p.id=@project"
		names = append(names, "project")
		args = append(args, id)
	}
	if tag := f.Get("tag"); tag != "" {
		q += " and exists(select 1 from " + s.values("p.tags_json") + " where labels.value=@tag)"
		names = append(names, "tag")
		args = append(args, tag)
	}
	if term := strings.TrimSpace(f.Get("q")); term != "" {
		q += ` and (lower(s.name) like lower(@pattern) escape '!' or lower(p.name) like lower(@pattern) escape '!' or exists(select 1 from service_addresses a where a.service_id=s.id and lower(a.name) like lower(@pattern) escape '!'))`
		names = append(names, "pattern")
		args = append(args, "%"+escaped(term)+"%")
	}
	result, err := s.paged(ctx, s.Bind(q, names...), args, "p.name,p.id,s.name,s.id", f, 12)
	if err != nil {
		return nil, err
	}
	rows := result["items"].([]Row)
	links, err := s.links(ctx, rows)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		r["favorite"] = r["favorite"] != nil
		r["tags"] = labels(r["tags"])
		r["addresses"] = list(links, r["id"])
	}
	return result, nil
}
func (s Reader) Options(ctx context.Context, f url.Values) (Row, error) {
	projects := "select distinct p.id,p.name,p.tags_json" + services + "where " + activeServices
	q := "select p.id,p.name from (" + projects + ") p"
	if f.Get("kind") == "tags" {
		q = "select distinct labels.value as id,labels.value as name from (" + projects + ") p cross join " + s.values("p.tags_json")
	}
	q = "select * from (" + q + ") choices"
	var args []any
	if term := strings.TrimSpace(f.Get("q")); term != "" {
		q += s.Bind(" where lower(name) like lower(@term) escape '!'", "term")
		args = append(args, "%"+escaped(term)+"%")
	}
	return s.paged(ctx, q, args, "name,id", f, 30)
}
