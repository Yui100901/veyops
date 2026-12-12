package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/google/uuid"
)

func (q *request) sourceReceipt(s sourceRequest, r sourceRemote) ([]any, error) {
	var owner, raw string
	err := q.row("select user_id,details_json from audit_logs where action='ai.source.branch' and resource_type='ai_source_branch' and resource_id=?", strings.TrimPrefix(s.Branch, "veyops-ai/")).Scan(&owner, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "AI 分支记录不存在")
	}
	if err != nil {
		return nil, err
	}
	if owner != q.user.ID {
		return nil, reject(403, "只能为本人创建的 AI 分支提交 PR")
	}
	a, err := parseObject(raw)
	if err != nil || a["projectId"] != s.ProjectID || a["repositoryId"] != s.RepositoryID || a["baseBranch"] != s.BaseBranch || a["baseCommit"] != s.BaseCommit ||
		a["branch"] != s.Branch || a["commitSha"] != s.CommitSHA || a["repositoryHash"] != r.hash {
		return nil, reject(409, "AI 分支不属于当前仓库、基线或绑定凭据")
	}
	files := items(a["files"])
	if len(files) == 0 || len(files) > 8 {
		return nil, reject(409, "AI 分支回执无效")
	}
	for _, f := range files {
		if name, _ := f.(string); !sourcePathAllowed(name) {
			return nil, reject(409, "AI 分支文件回执无效")
		}
	}
	return files, nil
}

func (q *request) prepareAgentSource(action string, args object) (object, error) {
	p, _, _, err := q.agentSourceBinding(action, args)
	return p, err
}

// Only local reads are allowed during proposal creation and approval.
func (q *request) agentSourceBinding(action string, args object) (object, sourceRequest, sourceRemote, error) {
	stage := map[string]string{"publish_source_branch": "BRANCH", "open_pull_request": "PULL_REQUEST"}[action]
	var r sourceRemote
	s, err := sourceRequestFrom(args, stage)
	if err != nil {
		return nil, s, r, err
	}
	r, err = q.agentSourceRepository(s)
	if err != nil {
		return nil, s, r, err
	}
	payload, err := parseObject(encode(s))
	if err != nil {
		return nil, s, r, err
	}
	preview := selectFields(payload, "projectId", "repositoryId", "baseBranch", "baseCommit", "title", "branch", "commitSha")
	preview["stage"], preview["repository"] = stage, r.html
	paths := []any{}
	if stage == "BRANCH" {
		for _, f := range s.Files {
			paths = append(paths, f.Path)
		}
	} else {
		paths, err = q.sourceReceipt(s, r)
		if err != nil {
			return nil, s, r, err
		}
	}
	preview["files"] = paths
	exposed := []string{s.ProjectID, s.RepositoryID, s.BaseBranch, s.BaseCommit, s.Title, s.Branch, s.CommitSHA, r.html}
	for _, f := range s.Files {
		exposed = append(exposed, f.Path, f.Content)
	}
	for _, v := range exposed {
		if strings.Contains(v, r.Password) {
			return nil, s, r, reject(400, "AI 源码变更包含仓库凭据")
		}
	}
	return object{"action": action, "projectId": s.ProjectID, "repositoryId": s.RepositoryID, "serverIds": []any{}, "payload": payload, "preview": preview,
		"bindingsHash": selectionHash([]any{stage, r.hash, s})}, s, r, nil
}

// The approval owner commits its single-use claim first. The final guard is
// invoked again at the HTTP write boundary, after the remote reads.
func (q *request) executeAgentSource(prepared object, guard func() error) (object, error) {
	invalid := reject(409, "仓库绑定或源码变更已修改")
	if q.tx != nil || guard == nil {
		return nil, invalid
	}
	actor := q.user.ID
	action, payload := field(prepared, "action"), obj(prepared["payload"])
	fresh, s, r, err := q.agentSourceBinding(action, payload)
	if err != nil {
		return nil, err
	}
	if fresh["bindingsHash"] != prepared["bindingsHash"] || s.ProjectID != prepared["projectId"] || s.RepositoryID != prepared["repositoryId"] {
		return nil, invalid
	}
	check := func() error {
		if err := guard(); err != nil {
			return err
		}
		if q.user.ID != actor || q.tx != nil {
			return invalid
		}
		next, err := q.prepareAgentSource(action, payload)
		if err != nil {
			return err
		}
		if next["bindingsHash"] != fresh["bindingsHash"] {
			return invalid
		}
		return nil
	}
	if err = check(); err != nil {
		return nil, err
	}
	var result object
	paths := items(at(fresh, "preview", "files"))
	if action == "publish_source_branch" {
		result, err = q.pushAgentBranch(s, r, paths, check)
	} else {
		result, err = q.openAgentPull(s, r, paths, check)
	}
	if err != nil {
		return nil, err
	}
	return object{"sourceChange": result}, nil
}

// A committed remote action must be recorded even if the caller disconnects.
func (q *request) auditAgentSource(action, id string, details object) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 5*time.Second)
	defer cancel()
	detached := *q
	detached.Request = q.WithContext(ctx)
	return detached.audit(action, "ai_source_branch", id, details)
}

func (q *request) pushAgentBranch(s sourceRequest, r sourceRemote, paths []any, check func() error) (object, error) {
	id := uuid.NewString()
	branch := "veyops-ai/" + id
	commit, err := r.PushReview(q.Context(), s.BaseBranch, s.BaseCommit, id, s.Title, s.Files, check)
	if err != nil {
		var p *problem
		switch {
		case errors.As(err, &p):
			return nil, p
		case errors.Is(err, gitmetadata.ErrReviewBase):
			return nil, reject(409, "远端基线提交已变化，须重新核对源码变更")
		case errors.Is(err, gitmetadata.ErrReviewFile):
			return nil, reject(400, "AI 源码变更必须指向已有的普通非可执行文件")
		case errors.Is(err, gitmetadata.ErrReviewUnchanged):
			return nil, reject(400, "AI 源码变更与基线内容相同")
		case errors.Is(err, gitmetadata.ErrReviewPush):
			return nil, reject(502, "AI 分支提交结果未确认，请核查分支 "+branch)
		default:
			return nil, reject(502, "Git 仓库操作失败，请核查仓库状态与凭据权限")
		}
	}
	result := object{"projectId": s.ProjectID, "repositoryId": s.RepositoryID, "baseBranch": s.BaseBranch, "baseCommit": s.BaseCommit, "branch": branch, "commitSha": commit, "files": paths, "repositoryHash": r.hash}
	if err = q.auditAgentSource("ai.source.branch", id, result); err != nil {
		return nil, reject(502, "AI 分支回执未保存，请核查分支 "+branch)
	}
	delete(result, "repositoryHash")
	result["id"], result["kind"] = id, "SOURCE_BRANCH"
	return result, nil
}

func (q *request) openAgentPull(s sourceRequest, r sourceRemote, paths []any, check func() error) (object, error) {
	id := strings.TrimPrefix(s.Branch, "veyops-ai/")
	var prior string
	err := q.row("select details_json from audit_logs where resource_type='ai_source_branch' and resource_id=? and action='ai.source.pull_request' and user_id=?", id, q.user.ID).Scan(&prior)
	if err == nil {
		value, err := parseObject(prior)
		n, ok := value["number"].(float64)
		if err != nil || !ok || n < 1 || n > 1<<53-1 || float64(int64(n)) != n || value["kind"] != "PULL_REQUEST" || value["id"] != id || value["url"] != r.html+"/"+r.pullPath+"/"+strconv.FormatInt(int64(n), 10) {
			return nil, reject(409, "PR 回执无效")
		}
		return selectFields(value, "id", "kind", "number", "url"), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 45*time.Second)
	defer cancel()
	refs, err := getRefs(ctx, r.URL, r.User, r.Password)
	if err != nil {
		return nil, reject(502, "Git 仓库核验失败")
	}
	heads := map[string]string{}
	for _, ref := range refs.Branches {
		heads[ref.Name] = ref.SHA
	}
	if heads[s.BaseBranch] != s.BaseCommit || heads[s.Branch] != s.CommitSHA {
		return nil, reject(409, "远端分支提交已变化，须重新核对源码变更")
	}
	if err = check(); err != nil {
		return nil, err
	}
	// The durable claim is intentionally retained after an ambiguous response.
	var claimed string
	err = q.row(`insert into audit_logs(id,actor_type,user_id,action,resource_type,resource_id,details_json,created_at)
 values(?,'USER',?,'ai.source.pull_request_requested','ai_source_branch',?,?,?) on conflict(id) do nothing returning id`,
		id, q.user.ID, id, encode(object{"branch": s.Branch, "commitSha": s.CommitSHA}), now()).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(409, "该分支已提交过 PR 创建请求，请先核查远端分支 "+s.Branch)
	}
	if err != nil {
		return nil, err
	}
	var body strings.Builder
	fmt.Fprintf(&body, "VeyOps AI prepared this change for human review.\n\nBase commit: %s\n", s.BaseCommit)
	for _, f := range paths {
		fmt.Fprintf(&body, "\n- %c%s%c", 96, f, 96)
	}
	data := object{"head": s.Branch, "base": s.BaseBranch, "title": s.Title, "body": body.String()}
	accept, auth := "application/json", "token "
	if r.provider == "GITHUB" {
		data["draft"], data["maintainer_can_modify"] = true, false
		accept, auth = "application/vnd.github+json", "Bearer "
	}
	req, err := http.NewRequestWithContext(q.Context(), "POST", r.api+"/pulls", strings.NewReader(encode(data)))
	uncertain := reject(502, "PR 创建结果未确认，请核查分支 "+s.Branch)
	if err != nil {
		return nil, uncertain
	}
	req.Header.Set("Authorization", auth+r.Password)
	req.Header.Set("Accept", accept)
	req.Header.Set("Content-Type", "application/json")
	c := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return nil, uncertain
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, uncertain
	}
	const max = 128 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	var reply struct {
		Number int64 `json:"number"`
	}
	if err != nil || len(raw) > max || json.Unmarshal(raw, &reply) != nil || reply.Number < 1 || reply.Number > 1<<53-1 {
		return nil, uncertain
	}
	result := object{"id": id, "kind": "PULL_REQUEST", "number": float64(reply.Number), "url": r.html + "/" + r.pullPath + "/" + strconv.FormatInt(reply.Number, 10)}
	if err = q.auditAgentSource("ai.source.pull_request", id, result); err != nil {
		return nil, uncertain
	}
	return result, nil
}
