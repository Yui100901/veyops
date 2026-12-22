package catalog

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func (s Reader) Projects(ctx context.Context, f url.Values) (Row, error) {
	base := " from projects p where " + visible
	var names []string
	var args []any
	if id := f.Get("projectId"); id != "" {
		base += " and p.id=@project"
		names = append(names, "project")
		args = append(args, id)
	}
	tagRows, err := s.query(ctx, s.Bind("select distinct p.tags_json"+base, names...), args...)
	if err != nil {
		return nil, err
	}
	tags := []string{}
	seen := map[string]bool{}
	for _, r := range tagRows {
		for _, t := range labels(r["tags_json"]) {
			if !seen[t] {
				tags = append(tags, t)
				seen[t] = true
			}
		}
	}
	collate.New(language.English).SortStrings(tags)
	if t := f.Get("tag"); t != "" {
		base += " and exists(select 1 from " + s.values("p.tags_json") + " where labels.value=@tag)"
		names = append(names, "tag")
		args = append(args, t)
	}
	service := f.Get("serviceId")
	if service != "" {
		base += " and exists(select 1 from services s where s.project_id=p.id and s.archived_at is null and s.id=@service)"
		names = append(names, "service")
		args = append(args, service)
	}
	term := strings.ToLower(strings.TrimSpace(f.Get("q")))
	if term != "" {
		matches := func(col string) string {
			unicode := col + " glob '*[^ -~]*'"
			if s.Dialect == "postgres" {
				unicode = "octet_length(" + col + ")<>length(" + col + ")"
			}
			return "(lower(" + col + ") like @term escape '!' or " + unicode + ")"
		}
		base += " and (" + matches("p.name") + " or " + matches("p.slug") + " or exists(select 1 from " + s.values("p.tags_json") + " where " + matches("labels.value") + ") or exists(select 1 from services s left join service_addresses a on a.service_id=s.id where s.project_id=p.id and s.archived_at is null and (" + matches("s.name") + " or " + matches("a.name") + " or " + matches("a.url") + " or a.binding_server_id is not null)))"
		names = append(names, "term")
		args = append(args, "%"+escaped(term)+"%")
	}
	q := "select p.id,p.name,p.slug,p.tags_json,coalesce((select flows_enabled from project_workspaces w where w.project_id=p.id),1) as flows_enabled,coalesce((select delivery_enabled from project_workspaces w where w.project_id=p.id),1) as delivery_enabled" + base
	paginated := f.Has("page") || f.Has("pageSize")
	abnormal := f.Get("abnormal") == "true"
	if paginated && term == "" && !abnormal {
		result, e := s.paged(ctx, s.Bind(q, names...), args, "p.name,p.id", f, 10)
		if e != nil {
			return nil, e
		}
		cards, e := s.cards(ctx, result["items"].([]Row), service, term, false, true)
		if e != nil {
			return nil, e
		}
		delete(result, "items")
		result["projects"] = cards
		result["tags"] = tags
		return result, nil
	}
	all := []Row{}
	last := []Row{}
	total := 0
	requested := max(1, int(number(f.Get("page"))))
	_, size := page(0, f, 10)
	var cursor Row
	for {
		suffix := ""
		batchNames := slices.Clone(names)
		batchArgs := slices.Clone(args)
		if cursor != nil {
			suffix = " and (p.name>@afterName or (p.name=@afterName and p.id>@afterId))"
			batchNames = append(batchNames, "afterName", "afterId")
			batchArgs = append(batchArgs, cursor["name"], cursor["id"])
		}
		batch, e := s.query(ctx, s.Bind(q+suffix+" order by p.name,p.id limit 50", batchNames...), batchArgs...)
		if e != nil {
			return nil, e
		}
		if len(batch) == 0 {
			break
		}
		cursor = batch[len(batch)-1]
		cards, e := s.cards(ctx, batch, service, term, abnormal, abnormal || !paginated)
		if e != nil {
			return nil, e
		}
		for _, r := range cards {
			if paginated {
				if total%size == 0 {
					last = []Row{}
				}
				last = append(last, r)
			}
			if !paginated || total/size+1 == requested {
				all = append(all, r)
			}
			total++
		}
		if len(batch) < 50 {
			break
		}
	}
	result := Row{"tags": tags}
	if paginated {
		p, _ := page(total, f, size)
		result["total"] = total
		result["page"] = p
		result["pageSize"] = size
		if p != requested {
			all = last
		}
		if !abnormal {
			all, err = s.status(ctx, all, false)
			if err != nil {
				return nil, err
			}
		}
	}
	result["projects"] = all
	return result, nil
}
func (s Reader) cards(ctx context.Context, projects []Row, service, term string, abnormal, status bool) ([]Row, error) {
	q := "select id,name,project_id from services s where archived_at is null and not exists(select 1 from project_workspaces w where w.project_id=s.project_id and w.delivery_enabled=0) and project_id in (select value from " + s.values("@projects") + ")"
	args := []any{packed(projects, "id")}
	if service != "" {
		q += " and id=@service"
		args = append(args, service)
	}
	services, err := s.query(ctx, s.Bind(q+" order by name,id", "projects", "service"), args...)
	if err != nil {
		return nil, err
	}
	links, err := s.links(ctx, services)
	if err != nil {
		return nil, err
	}
	byProject := map[string][]Row{}
	for _, r := range services {
		key := str(r["project_id"])
		delete(r, "project_id")
		r["addresses"] = list(links, r["id"])
		byProject[key] = append(byProject[key], r)
	}
	matches := func(v any) bool { return strings.Contains(strings.ToLower(str(v)), term) }
	out := []Row{}
	for _, p := range projects {
		flows, delivery := p["flows_enabled"] != int64(0), p["delivery_enabled"] != int64(0)
		delete(p, "flows_enabled")
		delete(p, "delivery_enabled")
		if !flows || !delivery {
			p["workspace"] = Row{"flows": flows, "delivery": delivery}
		}
		tags := labels(p["tags_json"])
		delete(p, "tags_json")
		p["tags"] = tags
		hit := matches(p["name"]) || matches(p["slug"]) || slices.ContainsFunc(tags, func(t string) bool { return matches(t) })
		selected := []Row{}
		for _, svc := range list(byProject, p["id"]) {
			if hit || matches(svc["name"]) || slices.ContainsFunc(svc["addresses"].([]Row), func(a Row) bool { return matches(a["name"]) || matches(a["url"]) }) {
				selected = append(selected, svc)
			}
		}
		if len(selected) > 0 || (hit && service == "") {
			p["services"] = selected
			out = append(out, p)
		}
	}
	if status {
		return s.status(ctx, out, abnormal)
	}
	return out, nil
}
