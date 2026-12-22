package control

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

// Push filters are a property of a reviewed Gitea rule. No delivery can
// select a source, grant, credential, repository URL or execution target.
func validatePushFilter(cfg object) error {
	f := obj(cfg["pushFilter"])
	if cfg["webhookProtocol"] != "GITEA" || cfg["tagPattern"] != nil || cfg["ref"] != nil || cfg["refPrefix"] != nil ||
		len(f) == 0 || !known(f, "branches", "excludeBranches", "paths", "excludePaths") || f["branches"] == nil && f["excludeBranches"] != nil {
		return reject(400, "推送过滤仅支持 Gitea 分支推送。请指定允许分支或变更路径，勿同时配置标签和引用条件")
	}
	for key, raw := range f {
		list := items(raw)
		if len(list) == 0 || len(list) > 32 {
			return reject(400, "每组推送条件需要 1 至 32 项")
		}
		seen := map[string]bool{}
		for _, entry := range list {
			s, ok := entry.(string)
			if !ok || len(s) > 255 || seen[s] || s == "" || strings.TrimSpace(s) != s || strings.ContainsFunc(s, unicode.IsControl) || redactLogText(s, nil) != s {
				return reject(400, "推送条件无效、重复或包含敏感信息")
			}
			seen[s] = true
			if key == "branches" || key == "excludeBranches" {
				base := strings.TrimSuffix(s, "/*")
				if !validRef(base) || base == "refs" || strings.HasPrefix(base, "refs/") {
					return reject(400, "请填写分支名或带 /* 的分支前缀，例如 release/*")
				}
			} else {
				base := strings.TrimSuffix(s, "/**")
				if base == "" || base == "." || base == ".." || path.IsAbs(base) || path.Clean(base) != base || strings.HasPrefix(base, "../") || strings.ContainsAny(base, "\\:*?[]") {
					return reject(400, "请填写仓库内相对文件路径，目录末尾加 /**")
				}
			}
		}
	}
	return nil
}

func matchesPushList(raw any, name, suffix string) bool {
	for _, value := range items(raw) {
		pattern, _ := value.(string)
		if base, ok := strings.CutSuffix(pattern, suffix); ok {
			if strings.HasPrefix(name, base+"/") {
				return true
			}
		} else if name == pattern {
			return true
		}
	}
	return false
}

func acceptsPushBranch(cfg object, ref string) bool {
	f := obj(cfg["pushFilter"])
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	return ok && validRef(name) && matchesPushList(f["branches"], name, "/*") && !matchesPushList(f["excludeBranches"], name, "/*")
}

func filtersPaths(cfg object) bool {
	f := obj(cfg["pushFilter"])
	return f["paths"] != nil || f["excludePaths"] != nil
}

func acceptsPushPaths(cfg object, paths map[string]bool) bool {
	f := obj(cfg["pushFilter"])
	for name := range paths {
		if !matchesPushList(f["excludePaths"], name, "/**") && (f["paths"] == nil || matchesPushList(f["paths"], name, "/**")) {
			return true
		}
	}
	return false
}

func (q *request) checkPushPaths(r *graphRule, s triggerCheckout, meta object, head string) (bool, error) {
	base := field(meta, "pushBase")
	if !deliveryCommit.MatchString(base) || len(base) != len(head) {
		return false, hookProblem("RANGE_UNVERIFIED")
	}
	repo, err := q.repoState(r.project, s.repository)
	if err != nil || triggerRepositoryBinding(repo) != s.binding {
		return false, hookProblem("RULE_CHANGED")
	}
	user, pass, err := q.checkoutAuth(repo)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
	defer cancel()
	select {
	case q.api.refSlots <- struct{}{}:
		defer func() { <-q.api.refSlots }()
	case <-ctx.Done():
		return false, hookProblem("SOURCE_UNAVAILABLE")
	}
	remote := gitmetadata.Repository{URL: s.clone, User: user, Password: pass}
	paths, err := remote.PushPaths(ctx, s.ref, head, base, field(meta, "commitSha"))
	if errors.Is(err, gitmetadata.ErrPushRange) {
		return false, hookProblem("RANGE_UNVERIFIED")
	}
	if err != nil {
		return false, hookProblem("SOURCE_UNAVAILABLE")
	}
	meta["changedPathCount"] = len(paths)
	match := acceptsPushPaths(r.cfg, paths)
	meta["pathMatched"] = match
	return match, nil
}
