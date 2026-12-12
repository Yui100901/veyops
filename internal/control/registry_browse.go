package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/go-chi/chi/v5"
)

func (q *request) browseRegistry(tags bool) (any, error) {
	id := chi.URLParam(q.Request, "id")
	args := q.URL.Query()
	repo := ""
	if tags {
		repo = args.Get("repository")
		if len(args["repository"]) != 1 || !registryapi.ValidName(repo, false) {
			return nil, reject(400, "请输入有效的镜像库路径")
		}
	}
	after := args.Get("after")
	if args.Has("after") && (len(args["after"]) != 1 || !registryapi.ValidName(after, tags)) {
		return nil, reject(400, "无效的分页标记")
	}
	row, e := q.registryRow(id, false)
	if e != nil {
		return nil, e
	}
	binding, e := q.registryBinding(row)
	if e != nil {
		return nil, e
	}
	return q.registryImagePage(row, binding, repo, after, nil)
}

func (q *request) registryImagePage(row object, binding usageBinding, repo, after string, filter func([]object) []object) (any, error) {
	id, tags := field(row, "id"), repo != ""
	user, pass, e := q.openRegistryBinding(binding)
	if e != nil {
		return nil, e
	}
	client, e := registryapi.Distribution(field(row, "registry_url"), user, pass, repo, q.api.RegistryTransport)
	if e != nil {
		return nil, reject(400, "镜像仓库连接配置无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
	defer cancel()
	page, e := registryapi.Page(ctx, client, repo, after)
	if e != nil {
		return nil, reject(502, "无法读取 Registry，请核对读取权限、仓库路径和证书")
	}
	if page.Next != "" && !registryapi.ValidName(page.Next, tags) {
		return nil, reject(502, "Registry 分页标记无效")
	}
	if page.Names == nil {
		page.Names = []string{}
	}
	for _, n := range page.Names {
		if !registryapi.ValidName(n, tags) {
			return nil, reject(502, "Registry 返回无效条目")
		}
	}
	repos := page.Names
	if tags {
		repos = []string{repo}
	}
	linked, e := q.registryArtifacts(row, repos)
	if e != nil {
		return nil, e
	}
	if filter != nil {
		for name, links := range linked {
			linked[name] = filter(links)
		}
	}
	result := object{"registryId": id}
	if page.Next != "" {
		result["next"] = page.Next
	}
	if tags {
		if filter == nil {
			result["canExportArchive"] = q.user.Role == "ADMIN" || q.user.Role == "OPERATOR"
		}
		result["repository"] = repo
		result["tags"] = page.Names
		result["artifacts"] = linked[repo]
		digests := object{}
		if len(linked[repo]) > 0 {
			digests = tagDigests(q.Context(), client, repo, page.Names)
		}
		result["tagDigests"] = digests
	} else {
		result["repositories"] = page.Names
		result["repositoryArtifacts"] = linked
	}
	return q.write(signed, false, func(q *request) (any, error) {
		var check string
		e := q.row("update registries set cache_revision=cache_revision where id=? and cache_revision=? returning id", id, row["cache_revision"]).Scan(&check)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(409, "镜像仓库连接已更改，请刷新")
		}
		if e != nil {
			return nil, e
		}
		return result, q.cacheRegistryPage(id, repo, after, page)
	})
}
func tagDigests(ctx context.Context, c images.Registry, repo string, tags []string) object {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := object{}
	jobs := make(chan string, len(tags))
	for _, tag := range tags {
		if _, exists := out[tag]; !exists {
			out[tag] = nil
			jobs <- tag
		}
	}
	close(jobs)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range min(len(out), 4) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tag := range jobs {
				if ctx.Err() != nil {
					return
				}
				if d, e := registryapi.Digest(ctx, c, repo, tag); e == nil {
					mu.Lock()
					out[tag] = d
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return out
}
func (q *request) registryArtifacts(r object, repos []string) (map[string][]object, error) {
	prefix := field(r, "registry_url") + "/"
	out := map[string][]object{}
	names := []string{}
	seen := map[string]map[string]bool{}
	for _, repo := range repos {
		out[repo] = []object{}
		names = append(names, prefix+repo)
		seen[repo] = map[string]bool{}
	}
	if len(names) == 0 {
		return out, nil
	}
	rows, e := q.rows("select a.id,a.logical_artifact_id,a.project_id,p.name as project_name,a.artifact_definition_id,d.name,a.artifact_name,a.storage_type,a.storage_key,a.physical_json from artifacts a join projects p on p.id=a.project_id left join project_artifact_definitions d on d.id=a.artifact_definition_id where p.deleted_at is null and a.artifact_type='DOCKER_IMAGE' and a.lifecycle_state='ACTIVE' and a.pruned_at is null and a.temporary_root_id is null and (a.registry_id=? or (a.registry_id is null and a.image_repository in ("+q.listParam()+"))) order by a.created_at desc,a.id", r["id"], encode(names))
	if e != nil {
		return nil, e
	}
	for _, v := range rows {
		ref := field(v, "storage_key")
		if v["storage_type"] != "REGISTRY_IMAGE" {
			var physical struct{ PublishedImage struct{ Reference string } }
			if raw := field(v, "physical_json"); raw != "" && json.Unmarshal([]byte(raw), &physical) != nil {
				continue
			}
			ref = physical.PublishedImage.Reference
		}
		relative, ok := strings.CutPrefix(ref, prefix)
		if !ok {
			continue
		}
		repo, digest, ok := strings.Cut(relative, "@")
		if !ok || seen[repo] == nil || !dockerinventory.ImageID.MatchString(digest) {
			continue
		}
		id := field(v, "logical_artifact_id")
		if id == "" {
			id = field(v, "id")
		}
		if seen[repo][id] {
			continue
		}
		seen[repo][id] = true
		name := field(v, "name")
		if name == "" {
			name = field(v, "artifact_name")
		}
		if name == "" {
			name = id
		}
		out[repo] = append(out[repo], object{"artifactId": id, "projectId": v["project_id"], "projectName": v["project_name"], "definitionId": v["artifact_definition_id"], "name": name, "reference": ref, "digest": digest})
	}
	return out, nil
}
func (q *request) cacheRegistryPage(id, repo, after string, p images.Page) error {
	table, col, predicate := "registry_repositories", "repository", "registry_id=?"
	args := []any{id}
	if repo != "" {
		if _, e := q.exec("insert into registry_repositories(registry_id,repository) values(?,?) on conflict do nothing", id, repo); e != nil {
			return e
		}
		table, col, predicate = "registry_tags", "tag", "registry_id=? and repository=?"
		args = append(args, repo)
	}
	collation := " collate binary"
	if q.api.Database.Dialect == "postgres" {
		collation = " collate \"C\""
	}
	list := encode(p.Names)
	if p.Next == "" || (slices.Contains(p.Names, p.Next) && p.Next > after) {
		rangeColumn := col + collation
		where := predicate + " and " + rangeColumn + ">?"
		params := append(slices.Clone(args), after)
		if p.Next != "" {
			where += " and " + rangeColumn + "<=?"
			params = append(params, p.Next)
		}
		_, e := q.exec("delete from "+table+" where "+where+" and "+col+" not in ("+q.listParam()+")", append(params, list)...)
		if e != nil {
			return e
		}
	}
	names := "with names(entry) as (" + q.listParam() + ") "
	if repo == "" {
		_, e := q.exec(names+"insert into registry_repositories(registry_id,repository) select distinct ?,entry from names where true on conflict do nothing", list, id)
		return e
	}
	_, e := q.exec(names+"insert into registry_tags(registry_id,repository,tag,page_after) select distinct ?,?,entry,nullif(?,'') from names where true on conflict(registry_id,repository,tag) do update set page_after=excluded.page_after", list, id, repo, after)
	return e
}
