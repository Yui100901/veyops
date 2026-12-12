package control

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/go-chi/chi/v5"
)

func (a *API) liveRepository(q *request) (any, error) {
	project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "repo")
	row, e := q.repoState(project, id)
	if e != nil {
		return nil, e
	}
	addr, e := repoURL(field(row, "clone_url"))
	if e != nil {
		return nil, e
	}
	user, secret, e := q.checkoutAuth(row)
	if e != nil {
		return nil, reject(400, "仓库凭据无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 25*time.Second)
	defer cancel()
	select {
	case a.refSlots <- struct{}{}:
		defer func() { <-a.refSlots }()
	case <-ctx.Done():
		return nil, reject(503, "仓库查询繁忙")
	}
	remote := gitmetadata.Repository{URL: addr, User: user, Password: secret}
	action := q.URL.Path[strings.LastIndex(q.URL.Path, "/")+1:]
	query := q.URL.Query()
	limit := 20
	branch := query.Get("branch")
	if action == "commits" {
		for key, v := range query {
			if len(v) != 1 || key != "limit" && key != "branch" {
				return nil, reject(400, "提交查询参数无效")
			}
		}
		if query.Has("limit") {
			limit, e = strconv.Atoi(query.Get("limit"))
			if e != nil || limit < 1 || limit > 50 || strconv.Itoa(limit) != query.Get("limit") {
				return nil, reject(400, "提交查询数量必须在 1 到 50 之间")
			}
		}

		if query.Has("branch") && !validRef(branch) {
			return nil, reject(400, "请选择有效分支")
		}
	}
	var result any
	if action == "environment-files" {
		sha := strings.ToLower(query.Get("commitSha"))
		if !objectID.MatchString(sha) {
			return nil, reject(400, "请选择完整 Git Commit SHA")
		}
		files, err := remote.EnvironmentFiles(ctx, sha)
		if err != nil {
			return nil, reject(502, "仓库文件查询失败")
		}
		result = object{"files": files}
	} else {
		refs, err := getRefs(ctx, addr, user, secret)
		if err != nil {
			return nil, reject(502, "Git 仓库查询失败，请检查仓库地址与凭据")
		}
		switch action {
		case "connection":
			result = object{"ok": true, "defaultBranch": refs.Default}
		case "branches":
			result = object{"branches": refs.Branches, "defaultBranch": refs.Default}
		case "commits":

			if !query.Has("branch") && refs.Default != nil {
				branch = *refs.Default
			}
			if !validRef(branch) {
				return nil, reject(400, "请选择有效分支")
			}
			var sha string
			for _, r := range refs.Branches {
				if r.Name == branch {
					sha = r.SHA
					break
				}
			}
			if sha == "" {
				return nil, reject(502, "仓库中没有选中的分支")
			}
			commits, err := remote.History(ctx, branch, sha, limit)
			if err != nil {
				return nil, reject(502, "提交查询失败，请重新选择可访问的分支")
			}
			result = object{"branch": branch, "commits": commits}
		}
	}
	if e = q.authorize(operator, false); e != nil {
		return nil, e
	}
	current, e := q.repoState(project, id)
	if e != nil {
		return nil, e
	}
	for _, key := range []string{"clone_url", "credential_id", "credential_status", "current_nonce"} {
		if current[key] != row[key] {
			return nil, reject(409, "查询期间仓库或凭据已变化，请重试")
		}
	}
	return result, nil
}
