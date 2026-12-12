package control

import (
	"database/sql"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/secrets"
)

func agentSourceSchemas() []object {
	text := object{"type": "string"}
	file := object{"type": "object", "additionalProperties": false, "properties": object{"path": text, "content": text}, "required": []string{"path", "content"}}
	files := object{"type": "array", "minItems": 1, "maxItems": 8, "items": file}
	tool := func(name, desc string, extra object, required ...string) object {
		props := object{"projectId": text, "repositoryId": text, "baseBranch": text, "baseCommit": text, "title": text}
		for k, v := range extra {
			props[k] = v
		}
		keys := append([]string{"projectId", "repositoryId", "baseBranch", "baseCommit", "title"}, required...)
		return object{"type": "function", "function": object{"name": name, "description": desc, "parameters": object{"type": "object", "additionalProperties": false, "properties": props, "required": keys}}}
	}
	return []object{
		tool("draft_source_change", "给出源代码修改建议，供用户审阅，不写入仓库", object{"description": text, "files": files}, "description"),
		tool("publish_source_branch", "基于已登记仓库的固定基线和限定文件变更申请推送独立评审分支", object{"files": files}, "files"),
		tool("open_pull_request", "从本用户已提交的 VeyOps 评审分支申请创建待人工审查的 PR", object{"branch": text, "commitSha": text, "description": text}, "branch", "commitSha"),
	}
}

var (
	sourceCodeSuffix    = regexp.MustCompile(`(?i)\.(cjs|cs|go|java|js|jsx|kt|mjs|php|py|rb|rs|ts|tsx)$`)
	sourceExcluded      = regexp.MustCompile(`(?i)^(secrets?|credentials?|private|config|scripts?|workflows?|hooks?|node_modules|vendor|dist|build|migrations?)$`)
	sourceSensitiveName = regexp.MustCompile(`(?i)(^|[._-])(secrets?|credentials?|password|private|tokens?|config|settings|hooks?|workflow)([._-]|$)`)
	sourceBranchPattern = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._/-]{0,125}$`)
	sourceURLPart       = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)
	sourceCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func sourcePathAllowed(name string) bool {
	if len(name) > 180 {
		return false
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if !accountPattern.MatchString(part) || strings.HasSuffix(part, ".") || sourceExcluded.MatchString(part) {
			return false
		}
	}
	if sourceSensitiveName.MatchString(parts[len(parts)-1]) {
		return false
	}
	lower := strings.ToLower(name)
	if slices.Contains([]string{"readme.md", "deploy.md", "deployment.md"}, lower) {
		return true
	}
	if parts[0] == "docs" {
		return len(parts) > 1 && strings.HasSuffix(lower, ".md")
	}
	root := 0
	if parts[0] == "apps" || parts[0] == "packages" {
		root = 2
	}
	return len(parts) > root+1 && slices.Contains([]string{"app", "client", "lib", "server", "src"}, parts[root]) && sourceCodeSuffix.MatchString(name)
}

func safeSourceText(s string, limit int, multiline bool) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= limit && redactModelText(s, "") == s &&
		!strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsControl(r) && !(multiline && strings.ContainsRune("\t\r\n", r)) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
		})
}

// Struct field order preserves the deployed TypeScript binding digest.
type sourceRequest struct {
	ProjectID    string                   `json:"projectId"`
	RepositoryID string                   `json:"repositoryId"`
	BaseBranch   string                   `json:"baseBranch"`
	BaseCommit   string                   `json:"baseCommit"`
	Title        string                   `json:"title"`
	Files        []gitmetadata.ReviewFile `json:"files,omitempty"`
	Branch       string                   `json:"branch,omitempty"`
	CommitSHA    string                   `json:"commitSha,omitempty"`
}

func sourceRequestFrom(args object, stage string) (sourceRequest, error) {
	s := sourceRequest{ProjectID: field(args, "projectId"), RepositoryID: field(args, "repositoryId"), BaseBranch: field(args, "baseBranch"), BaseCommit: field(args, "baseCommit"), Title: field(args, "title")}
	invalid := reject(400, "AI 源码变更需要已登记仓库、基线分支和完整提交 SHA")
	if !agentPolicyID(s.ProjectID) || s.ProjectID == systemProject || !agentPolicyID(s.RepositoryID) || !sourceCommitPattern.MatchString(s.BaseCommit) ||
		!sourceBranchPattern.MatchString(s.BaseBranch) || strings.Contains(s.BaseBranch, "..") || strings.HasPrefix(strings.ToLower(s.BaseBranch), "veyops-ai/") {
		return s, invalid
	}
	for _, part := range strings.Split(s.BaseBranch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return s, invalid
		}
	}
	if !safeSourceText(s.Title, 120, false) || strings.Contains(s.Title, "@") || strings.HasPrefix(s.Title, "-") {
		return s, reject(400, "AI 源码变更标题无效")
	}
	fields := []string{"projectId", "repositoryId", "baseBranch", "baseCommit", "title"}
	switch stage {
	case "BRANCH":
		fields = append(fields, "files")
	case "DRAFT":
		fields = append(fields, "files", "description")
	case "PULL_REQUEST":
		fields = append(fields, "branch", "commitSha", "description")
		s.Branch, s.CommitSHA = field(args, "branch"), field(args, "commitSha")
		id, ok := strings.CutPrefix(s.Branch, "veyops-ai/")
		if !ok || !agentPolicyID(id) || !sourceCommitPattern.MatchString(s.CommitSHA) {
			return s, reject(400, "提交 PR 需要本平台创建的独立 AI 分支和完整提交 SHA")
		}
	default:
		return s, invalid
	}
	if !known(args, fields...) {
		return s, invalid
	}
	if stage == "BRANCH" || args["files"] != nil {
		files := items(args["files"])
		if len(files) < 1 || len(files) > 8 {
			return s, reject(400, "AI 源码变更必须指定 1–8 个已有文件")
		}
		seen := map[string]bool{}
		total := 0
		for _, raw := range files {
			f := obj(raw)
			name, value := field(f, "path"), field(f, "content")
			total += len(value)
			if !known(f, "path", "content") || !sourcePathAllowed(name) {
				return s, reject(400, "AI 源码变更只允许修改已有源文件和部署文档")
			}
			if !safeSourceText(value, 24<<10, true) || total > 48<<10 || seen[strings.ToLower(name)] {
				return s, reject(400, "AI 源码变更存在重复路径、敏感内容或超出大小限制")
			}
			seen[strings.ToLower(name)] = true
			s.Files = append(s.Files, gitmetadata.ReviewFile{Path: name, Content: value})
		}
	}
	return s, nil
}

func agentSourceDraft(args object) (object, error) {
	s, err := sourceRequestFrom(args, "DRAFT")
	if err != nil {
		return nil, err
	}
	if !safeSourceText(field(args, "description"), 3000, true) {
		return nil, reject(400, "AI 源码修改建议无效或包含敏感内容")
	}
	out, err := parseObject(encode(s))
	if err != nil {
		return nil, err
	}
	out["notes"], out["draftOnly"] = args["description"], true
	return out, nil
}

type sourceRemote struct {
	gitmetadata.Repository
	provider, api, html, pullPath, hash string
}

func sourceLocation(provider, raw string) (sourceRemote, error) {
	var r sourceRemote
	invalid := reject(400, "AI 仓库写入仅支持 GitHub.com、HTTPS Gitea 或本机 Gitea")
	clone, err := repoURL(raw)
	if err != nil || strings.Contains(clone, "%") {
		return r, invalid
	}
	u, err := url.Parse(clone)
	if err != nil {
		return r, invalid
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 {
		return r, invalid
	}
	last := len(parts) - 1
	if strings.HasSuffix(strings.ToLower(parts[last]), ".git") {
		parts[last] = parts[last][:len(parts[last])-4]
	}
	for _, p := range parts {
		if !sourceURLPart.MatchString(p) {
			return r, invalid
		}
	}
	root := u.Scheme + "://" + u.Host
	path := strings.Join(parts[last-1:], "/")
	r.URL, r.provider = clone, provider
	switch {
	case provider == "GITHUB" && root == "https://github.com" && len(parts) == 2:
		r.api, r.pullPath = "https://api.github.com/repos/"+path, "pull"
	case provider == "GITEA" && (u.Scheme == "https" || slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname())):
		if last > 1 {
			root += "/" + strings.Join(parts[:last-1], "/")
		}
		r.api, r.pullPath = root+"/api/v1/repos/"+path, "pulls"
	default:
		return r, invalid
	}
	r.html = root + "/" + path
	return r, nil
}

func (q *request) agentSourceRepository(s sourceRequest) (sourceRemote, error) {
	var r sourceRemote
	if q.user.ID == "" || q.user.Role != "ADMIN" && q.user.Role != "OPERATOR" {
		return r, reject(403, "当前角色无权申请仓库写入")
	}
	row, err := q.repoState(s.ProjectID, s.RepositoryID)
	if err != nil {
		return r, err
	}
	unavailable := reject(404, "仓库不存在或没有绑定可用的 Git Token")
	if q.api.Vault == nil || row["credential_status"] != "ACTIVE" || row["credential_type"] != "GIT_TOKEN" {
		return r, unavailable
	}
	r, err = sourceLocation(field(row, "provider"), field(row, "clone_url"))
	if err != nil {
		return r, err
	}
	var v secrets.Envelope
	if err = q.row("select ciphertext,nonce,auth_tag from credentials where id=? and nonce=? and status='ACTIVE' and type='GIT_TOKEN'", row["credential_id"], row["current_nonce"]).Scan(&v.Ciphertext, &v.Nonce, &v.Tag); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, unavailable
		}
		return r, err
	}
	keys, err := q.api.Vault.Open(v)
	if err != nil {
		return r, unavailable
	}
	r.User, r.Password = keys["username"], keys["token"]
	if r.User == "" && r.provider == "GITHUB" {
		r.User = "x-access-token"
	}
	if r.User == "" || strings.Contains(r.User, ":") || len(r.Password) < 8 || strings.ContainsFunc(r.User+r.Password, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
		return r, reject(400, "AI 仓库写入需要有效的单行 Git Token，Gitea 还需要用户名")
	}
	r.hash = selectionHash([]any{s.ProjectID, s.RepositoryID, r.provider, row["clone_url"], row["credential_id"], v.Nonce})
	return r, nil
}
