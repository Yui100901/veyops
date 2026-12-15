package control

import (
	"context"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

const adviseProjectTool = "advise_project"

func agentRepositorySchema() object {
	text := object{"type": "string"}
	return object{"type": "function", "function": object{
		"name":        adviseProjectTool,
		"description": "读取授权仓库的构建清单、锁文件、框架和常用脚本名称。一次查一个仓库，可依次比较。可指定 branch 或 commitSha，省略时读取默认分支。普通草稿固定分析的提交。推送和轮询跟踪已分析的同一分支。",
		"parameters": object{"type": "object", "additionalProperties": false,
			"properties": object{"projectId": text, "repositoryId": text, "branch": text, "commitSha": text},
			"required":   []string{"projectId", "repositoryId"}},
	}}
}

type agentRepository struct {
	remote      gitmetadata.Repository
	revision    string
	branch, sha string
}

func (turn *chatTurn) repositoryGrant(q *request, args object) (agentRepository, error) {
	var grant agentRepository
	project, repo := field(args, "projectId"), field(args, "repositoryId")
	denied := reject(403, "仓库不在当前会话范围内")
	if q.user.Role != "OPERATOR" && q.user.Role != "ADMIN" || project == systemProject || turn.project != "" && project != turn.project || turn.page["repositoryId"] != nil && turn.page["repositoryId"] != repo {
		return grant, denied
	}
	switch field(turn.page, "kind") {
	case "", "REPOSITORY", "SERVICE":
	default:
		return grant, denied
	}
	invalid := reject(400, "仓库或所选版本无效")
	if !known(args, "projectId", "repositoryId", "branch", "commitSha") || !agentPolicyID(project) || !agentPolicyID(repo) {
		return grant, invalid
	}
	grant.branch, grant.sha = field(args, "branch"), strings.ToLower(field(args, "commitSha"))
	if args["commitSha"] != nil && !objectID.MatchString(grant.sha) || args["branch"] != nil && (!validRef(grant.branch) || grant.sha != "") {
		return grant, invalid
	}
	if pinned := field(turn.page, "commitSha"); pinned != "" {
		if grant.branch != "" || grant.sha != "" && grant.sha != pinned {
			return grant, denied
		}
		grant.sha = pinned
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return grant, err
	}
	for _, action := range []string{"get_project", adviseProjectTool} {
		if err := checkToolScope(scopes, action, project, nil, []string{repo}); err != nil {
			return grant, err
		}
	}
	row, err := q.repoState(project, repo)
	if err != nil {
		return grant, err
	}
	if grant.branch == "" && grant.sha == "" {
		grant.branch = field(row, "default_branch")
		if grant.branch != "" && !validRef(grant.branch) {
			return grant, invalid
		}
	}
	grant.revision = selectionHash(selectFields(row, "clone_url", "default_branch", "credential_id", "credential_status", "credential_type", "current_nonce", "updated_at"))
	grant.remote.URL, err = repoURL(field(row, "clone_url"))
	if err != nil {
		return grant, err
	}
	grant.remote.User, grant.remote.Password, err = q.checkoutAuth(row)
	if err != nil {
		return grant, reject(400, "仓库凭据无效")
	}
	return grant, nil
}

// Do not hold a database transaction while waiting on Git. Recheck the same
// credential revision, page, lease and actor before recording any evidence.
func (turn *chatTurn) adviseProject(q *request, args object) (any, error) {
	ctx, cancel := context.WithTimeout(q.Context(), 25*time.Second)
	defer cancel()
	select {
	case q.api.refSlots <- struct{}{}:
		defer func() { <-q.api.refSlots }()
	case <-ctx.Done():
		return nil, reject(503, "仓库查询繁忙")
	}
	raw, err := turn.read(q, func(r *request) (any, error) { return turn.repositoryGrant(r, args) })
	if err != nil {
		return nil, err
	}
	grant := raw.(agentRepository)
	remote := grant.remote
	sha := grant.sha
	analyzedBranch := grant.branch
	if sha == "" {
		refs, err := getRefs(ctx, remote.URL, remote.User, remote.Password)
		if err != nil {
			return nil, reject(422, "无法查询仓库分支")
		}
		branch := grant.branch
		if branch == "" && refs.Default != nil {
			branch = *refs.Default
		}
		analyzedBranch = branch
		for _, ref := range refs.Branches {
			if ref.Name == branch {
				sha = ref.SHA
				break
			}
		}
		if sha == "" {
			return nil, reject(422, "未找到仓库分支")
		}
	}
	files, err := remote.BuildFiles(ctx, sha)
	if err != nil {
		return nil, reject(422, "无法读取该提交的构建清单")
	}
	project, repo := field(args, "projectId"), field(args, "repositoryId")
	out, err := q.write(operator, false, func(r *request) (any, error) {
		if err := r.graphLock(); err != nil {
			return nil, err
		}
		if err := turn.check(r); err != nil {
			return nil, err
		}
		current, err := turn.repositoryGrant(r, args)
		if err != nil {
			return nil, err
		}
		if current != grant {
			return nil, reject(409, "分析期间仓库或凭据已变化")
		}
		if err := r.audit("ai.repository_analysis", "repository", repo, object{"projectId": project, "commitSha": sha, "fileCount": len(files)}); err != nil {
			return nil, err
		}
		metadata := object{"projectId": project, "repositoryId": repo, "commitSha": sha, "branch": nullText(analyzedBranch), "files": files}
		if turn.needsBuildHints() {
			if hints := manifestBuildHints(files); len(hints) > 0 {
				metadata["buildHints"] = hints
			}
		}
		return metadata, nil
	})
	if err != nil {
		return nil, err
	}
	if turn.analyzed == nil {
		turn.analyzed = map[string]agentRepository{}
	}
	grant.sha = sha
	grant.branch = analyzedBranch
	grant.remote = gitmetadata.Repository{}
	turn.analyzed[repo] = grant
	return out, nil
}
