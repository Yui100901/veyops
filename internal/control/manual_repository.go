package control

import (
	"github.com/Yui100901/veyops/internal/gitssh"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) manualRepository(q *request) (any, error) {
	project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "repo")
	saved, err := q.write(operator, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := q.project(project); err != nil {
			return nil, err
		}
		o, err := q.body("name", "cloneUrl", "provider", "description", "credentialId", "defaultBranch")
		if err != nil {
			return nil, err
		}
		return q.saveRepository(project, id, o, true)
	})
	if err != nil {
		return nil, err
	}
	row := saved.(object)
	if repoDto(row)["branchSyncStatus"] != "CURRENT" {
		select {
		case a.refSlots <- struct{}{}:
			defer func() { <-a.refSlots }()
		case <-q.Context().Done():
			return nil, q.Context().Err()
		}
		row, err = q.refreshRefs(project, field(row, "id"), 5*time.Second)
		if err != nil {
			return nil, err
		}
	}
	return repoDto(row), nil
}

func (q *request) saveRepository(project, id string, o object, reuse bool) (object, error) {
	var err error
	if v, ok := o["defaultBranch"]; ok && v != nil {
		if v, ok := v.(string); !ok || !validText(v, 0, 100) {
			return nil, reject(400, "默认分支无效")
		}
	}
	name, clone := field(o, "name"), field(o, "cloneUrl")
	if !validText(name, 1, 100) || !validText(clone, 1, 2048) {
		return nil, reject(400, "仓库参数无效")
	}
	httpRepo := !gitssh.Valid(clone)
	if httpRepo {
		clone, err = repoURL(clone)
		if err != nil {
			return nil, err
		}
	}
	old := object{"provider": "CUSTOM", "description": ""}
	create := id == ""
	if !create {
		old, err = q.repoState(project, id)
		if err != nil {
			return nil, err
		}
	}
	cred, provided := o["credentialId"]
	if !provided {
		cred = old["credential_id"]
	}
	if cred != nil {
		s, ok := cred.(string)
		if !ok {
			return nil, reject(400, "仓库凭据无效")
		}
		if _, err := uuid.Parse(s); err != nil {
			return nil, reject(400, "仓库凭据无效")
		}
	}
	if q.user.Role != "ADMIN" && (cred != old["credential_id"] || cred != nil && clone != old["clone_url"]) {
		return nil, reject(403, "仅管理员可修改仓库凭据或使用该凭据的地址")
	}
	if create && reuse {
		rows, err := q.repos(project)
		if err != nil {
			return nil, err
		}
		var bound, same []object
		for _, r := range rows {
			if cloneKey(field(r, "clone_url")) != cloneKey(clone) {
				continue
			}
			if r["git_remote_id"] != nil {
				bound = append(bound, r)
			} else if r["credential_id"] == cred {
				same = append(same, r)
			}
		}
		if len(bound) > 0 {
			same = bound
		}
		if len(same) > 1 {
			return nil, reject(409, "存在多个匹配的项目仓库，请选择已有记录")
		}
		if len(same) == 1 {
			if cred != nil && cred != same[0]["credential_id"] {
				return nil, reject(409, "项目已有该仓库，请在仓库编辑中修改检出凭据")
			}
			return same[0], nil
		}
	}
	if create {
		id = uuid.NewString()
	}
	changed := old["clone_url"] != clone || old["credential_id"] != cred
	if cred != nil && changed {
		var kind string
		rows, e := q.rows("select type,nonce from credentials where id=? and status='ACTIVE'", cred)
		if e != nil {
			return nil, e
		}
		if len(rows) > 0 {
			kind = field(rows[0], "type")
		}
		if httpRepo && !slices.Contains([]string{"GIT_PASSWORD", "GIT_TOKEN", "USERNAME_PASSWORD"}, kind) || !httpRepo && kind != gitssh.Kind {
			return nil, reject(400, "凭据无效或与仓库协议不匹配")
		}
		if !httpRepo {
			if _, e := q.gitIdentity(cred.(string), field(rows[0], "nonce"), clone); e != nil {
				return nil, reject(400, "Git SSH 专用密钥没有登记该仓库地址")
			}
		}
	}
	provider, desc := field(old, "provider"), field(old, "description")
	if v, ok := o["provider"]; ok {
		provider, _ = v.(string)
	}
	if _, ok := o["description"]; ok {
		var valid bool
		desc, valid = o["description"].(string)
		if !valid {
			return nil, reject(400, "仓库描述无效")
		}
	}
	if !validText(desc, 0, 2000) || !slices.Contains([]string{"GITHUB", "GITLAB", "GITEA", "BITBUCKET", "CUSTOM"}, provider) {
		return nil, reject(400, "仓库配置无效")
	}
	action := "repository.create"
	if create {
		_, err = q.exec("insert into repositories(id,project_id,name,clone_url,default_branch,credential_id,provider,description,created_at,updated_at) values(?,?,?,?,'',?,?,?,?,?)", id, project, name, clone, cred, provider, desc, now(), now())
	} else {
		action = "repository.update"
		var extra strings.Builder
		if changed {
			extra.WriteString(",default_branch='',branch_cache_json=null,branch_request_id=null,branch_error=null,branch_checked_at=null")
		}
		if old["git_source_id"] != nil && cloneKey(clone) != cloneKey(field(old, "clone_url")) {
			bound, e := q.rows("select clone_url from git_source_repos where source_id=? and remote_id=?", old["git_source_id"], old["git_remote_id"])
			if e != nil {
				return nil, e
			}
			if len(bound) == 0 || cloneKey(field(bound[0], "clone_url")) != cloneKey(clone) {
				extra.WriteString(",git_source_id=null,git_instance=null,git_remote_id=null")
			}
		}
		_, err = q.exec("update repositories set name=?,clone_url=?,credential_id=?,provider=?,description=?,updated_at=?"+extra.String()+" where id=? and project_id=?", name, clone, cred, provider, desc, max(now(), old["updated_at"].(int64)+1), id, project)
	}
	if err != nil {
		return nil, err
	}
	if err = q.audit(action, "project", project, object{"repositoryId": id}); err != nil {
		return nil, err
	}
	return q.repoState(project, id)
}
