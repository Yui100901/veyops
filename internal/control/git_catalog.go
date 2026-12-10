package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"regexp"
	"strconv"
	"strings"
)

var remoteID = regexp.MustCompile(`^[0-9]{1,24}$`)

func cloneKey(s string) string {
	v, e := repoURL(s)
	if e != nil {
		return s
	}
	return strings.TrimSuffix(strings.TrimRight(v, "/"), ".git")
}
func candidates(existing []object, instance string, item object) ([]object, bool) {
	out := []object{}
	for _, r := range existing {
		if r["git_instance"] == instance && r["git_remote_id"] == item["remote_id"] {
			return []object{r}, true
		}
		if r["git_remote_id"] == nil && cloneKey(field(r, "clone_url")) == cloneKey(field(item, "clone_url")) {
			out = append(out, r)
		}
	}
	return out, false
}
func (q *request) visible(source, term string, ids []string, offset int) ([]object, error) {
	sql := "select r.* from git_source_repos r join git_sources s on s.id=r.source_id left join credentials c on c.id=s.credential_id where s.id=? and s.enabled=1 and s.state='READY' and (s.credential_id is null or (c.status='ACTIVE' and c.nonce=s.cache_nonce))"
	args := []any{source}
	if q.user.Role != "ADMIN" {
		sql += " and (r.visibility='public' or s.share_private=1)"
	}
	if len(ids) > 0 {
		sql += " and r.remote_id in(" + q.listParam() + ")"
		args = append(args, encode(ids))
	}
	if term != "" {
		pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(term)) + "%"
		sql += " and (lower(r.full_path) like ? escape '!' or lower(r.name) like ? escape '!')"
		args = append(args, pattern, pattern)
	}
	return q.rows(sql+" order by r.full_path,r.remote_id limit 51 offset ?", append(args, offset)...)
}
func (q *request) repos(id string) ([]object, error) {
	return q.rows("select * from repositories where project_id=? and archived_at is null", id)
}
func catalogPage(q *request) (any, error) {
	id, source := chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "source")
	f := q.URL.Query()
	offset := 0
	if f.Has("offset") {
		n, e := strconv.Atoi(f.Get("offset"))
		if e != nil || n < 0 || n > 50000 {
			return nil, reject(400, "搜索或分页参数无效")
		}
		offset = n
	}
	term := f.Get("q")
	if !validText(term, 0, 256) {
		return nil, reject(400, "搜索或分页参数无效")
	}
	var ids []string
	if f.Has("ids") {
		ids = strings.Split(f.Get("ids"), ",")
		if len(ids) > 25 {
			return nil, reject(400, "最多可核对 25 个仓库编号")
		}
		for _, v := range ids {
			if !remoteID.MatchString(v) {
				return nil, reject(400, "仓库编号无效")
			}
		}
	}
	if e := q.project(id); e != nil {
		return nil, e
	}
	s, e := q.readableSource(source)
	if e != nil {
		return nil, e
	}
	items, e := q.visible(source, strings.TrimSpace(term), ids, offset)
	if e != nil {
		return nil, e
	}
	existing, e := q.repos(id)
	if e != nil {
		return nil, e
	}
	current, e := q.readableSource(source)
	if e != nil {
		return nil, e
	}
	if current["last_success"] != s["last_success"] || current["share_private"] != s["share_private"] || current["cache_nonce"] != s["cache_nonce"] {
		return nil, reject(409, "来源已刷新，请重新读取列表")
	}
	var next any
	if len(items) > 50 {
		next = offset + 50
		items = items[:50]
	}
	out := []object{}
	for _, r := range items {
		cs, _ := candidates(existing, field(s, "instance"), r)
		var repo any
		choices := []object{}
		if len(cs) == 1 {
			repo = cs[0]["id"]
		} else {
			for _, v := range cs {
				choices = append(choices, object{"id": v["id"], "name": v["name"]})
			}
		}
		out = append(out, object{"remoteId": r["remote_id"], "owner": r["owner"], "fullPath": r["full_path"], "name": r["name"], "description": r["description"], "webUrl": r["web_url"], "cloneUrl": r["clone_url"], "defaultBranch": r["default_branch"], "visibility": r["visibility"], "archived": r["archived"] == int64(1), "projectRepositoryId": repo, "candidates": choices})
	}
	return object{"next": next, "items": out}, nil
}
func repoDto(r object) object {
	var cache struct {
		DefaultBranch *string `json:"defaultBranch"`
		Branches      []struct{ Name string }
		Tags          []string
		SyncedAt      int64
	}
	raw := field(r, "branch_cache_json")
	_ = json.Unmarshal([]byte(raw), &cache)
	var names, tags, count any
	status := "PENDING"
	if raw != "" {
		list := []string{}
		for _, b := range cache.Branches {
			list = append(list, b.Name)
		}
		names = list
		if cache.Tags != nil {
			tags = cache.Tags
			count = len(cache.Tags)
		}
		status = "CURRENT"
		if cache.Tags == nil || cache.SyncedAt < now()-900000 {
			status = "STALE"
		}
	}
	if r["branch_error"] != nil && r["branch_error"] != "" {
		status = "ERROR"
	}
	return object{"id": r["id"], "name": r["name"], "cloneUrl": r["clone_url"], "provider": r["provider"], "defaultBranch": cache.DefaultBranch, "branchSyncStatus": status, "branchCount": len(cache.Branches), "branchNames": names, "tagCount": count, "tagNames": tags, "credentialId": r["credential_id"], "description": r["description"]}
}
func importRepos(q *request) (any, error) {
	id, source := chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "source")
	o, e := q.body("selections", "credentialId")
	if e != nil {
		return nil, e
	}
	if o["credentialId"] != nil && q.user.Role != "ADMIN" {
		return nil, reject(403, "仅管理员可绑定检出凭据")
	}
	rows, ok := o["selections"].([]any)
	if !ok || len(rows) < 1 || len(rows) > 25 {
		return nil, reject(400, "请选择 1–25 个仓库")
	}
	selected := []string{}
	chosen := map[string]string{}
	for _, v := range rows {
		m, ok := v.(map[string]any)
		remote := field(m, "remoteId")
		if !ok || !remoteID.MatchString(remote) {
			return nil, reject(400, "仓库编号无效")
		}
		if _, ok = chosen[remote]; ok {
			return nil, reject(400, "仓库选择重复")
		}
		for k := range m {
			if k != "remoteId" && k != "existingRepositoryId" {
				return nil, reject(400, "仓库选择无效")
			}
		}
		if m["existingRepositoryId"] != nil {
			if _, e = uuid.Parse(field(m, "existingRepositoryId")); e != nil {
				return nil, reject(400, "仓库选择无效")
			}
		}
		selected = append(selected, remote)
		chosen[remote] = field(m, "existingRepositoryId")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if e = q.project(id); e != nil {
		return nil, e
	}
	s, e := q.readableSource(source)
	if e != nil {
		return nil, e
	}
	items, e := q.visible(source, "", selected, 0)
	if e != nil {
		return nil, e
	}
	if len(items) != len(selected) {
		return nil, reject(409, "部分仓库已不可见，请刷新并重新选择")
	}
	by := map[string]object{}
	for _, i := range items {
		by[field(i, "remote_id")] = i
	}
	existing, e := q.repos(id)
	if e != nil {
		return nil, e
	}
	out := []importedRepo{}
	resultIds := []string{}
	for _, remote := range selected {
		item := by[remote]
		cs, _ := candidates(existing, field(s, "instance"), item)
		var r object
		if chosen[remote] != "" {
			for _, c := range cs {
				if c["id"] == chosen[remote] {
					r = c
				}
			}
			if r == nil {
				return nil, reject(409, "项目仓库匹配结果已变化，请重新选择")
			}
		} else if len(cs) > 1 {
			return nil, reject(409, "存在多个相同地址的项目仓库，请选择要关联的记录")
		} else if len(cs) == 1 {
			r = cs[0]
		}
		created := r == nil
		if created {
			if o["credentialId"] != nil {
				var ok bool
				if e = q.row("select exists(select 1 from credentials where id=? and status='ACTIVE' and type in ('GIT_TOKEN','GIT_PASSWORD','USERNAME_PASSWORD'))", field(o, "credentialId")).Scan(&ok); e != nil {
					return nil, e
				}
				if !ok {
					return nil, reject(400, "凭据无效或与仓库协议不匹配")
				}
			}
			rid := uuid.NewString()
			name := []rune(field(item, "name"))
			name = name[:min(len(name), 100)]
			rs, e := q.rows("insert into repositories(id,project_id,name,clone_url,default_branch,credential_id,provider,description,created_at,updated_at) values(?,?,?,?,'',?,?,?,?,?) returning *", rid, id, string(name), item["clone_url"], o["credentialId"], s["provider"], item["description"], now(), now())
			if e != nil {
				return nil, e
			}
			r = rs[0]
			existing = append(existing, r)
			if e = q.audit("repository.create", "project", id, object{"repositoryId": rid}); e != nil {
				return nil, e
			}
		}
		if r["git_source_id"] != source || r["git_remote_id"] != remote {
			if _, e = q.exec("update repositories set git_source_id=?,git_instance=?,git_remote_id=? where id=?", source, s["instance"], remote, r["id"]); e != nil {
				return nil, e
			}
			r["git_source_id"] = source
			r["git_instance"] = s["instance"]
			r["git_remote_id"] = remote
		}
		out = append(out, importedRepo{r, created})
		resultIds = append(resultIds, field(r, "id"))
	}
	return out, q.audit("project.git-source.import", "project", id, object{"sourceId": source, "repositoryIds": resultIds})
}
