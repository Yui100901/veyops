package control

import (
	"regexp"
	"strings"
)

// A ref lookup on a second branch must not silently retarget a webhook.
// Use the user's single explicit branch as a consistency check, never as a
// source of repository permissions. Mixed or negative examples are ambiguous.
var namedBranch = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])(?:refs/heads/)?([A-Za-z0-9_][A-Za-z0-9_./-]{0,254})[ \t]*分支`)

// Keep conditions on the named branch in scope even when a different
// sentence forbids publishing or generating an example script.
var draftExampleOptOut = regexp.MustCompile(`(?:不要|不用|无需|禁止|不需要)(?:生成|输出|编写|提供|添加|给出)\s*示例(?:脚本|代码|配置|命令)`)
var branchClause = regexp.MustCompile(`[，,。；;！？!?\n]`)
var branchAlternatives = regexp.MustCompile(`[A-Za-z0-9_-]\s*(?:、|或(?:者)?|和|以及|及|与)\s*[A-Za-z0-9_./-]+\s*分支|分支(?:为|是|[:：])?\s*[A-Za-z0-9_./-]+\s*(?:、|或(?:者)?)\s*[A-Za-z0-9_]`)
var branchAfterName = regexp.MustCompile(`分支(?:(?:[：:]|为|是)\s*|\s+)[\x60“「"]?(?:refs/heads/)?([A-Za-z0-9_][A-Za-z0-9_./-]{0,254})`)

func draftNamedBranch(text string) string {
	text = draftExampleOptOut.ReplaceAllString(text, "")
	for _, s := range []string{"排除", "不包括", "例如", "比如", "以外", "除外", "而非", "其他分支", "示例"} {
		if strings.Contains(text, s) {
			return ""
		}
	}
	if branchAlternatives.MatchString(text) {
		return ""
	}
	result := ""
	for _, clause := range branchClause.Split(text, -1) {
		if !strings.Contains(clause, "分支") {
			continue
		}
		for _, negative := range []string{"不要", "不再", "禁止", "不允许", "不使用", "不监听", "不检出", "不跟踪", "别用", "不轮询", "不需要"} {
			if strings.Contains(clause, negative) {
				return ""
			}
		}
		// In “dev 分支 Webhook” the trailing word is not another ref.
		// In “Git 分支为 dev” the leading word is only a qualifier.
		for _, pattern := range []*regexp.Regexp{namedBranch, branchAfterName} {
			found := false
			for _, m := range pattern.FindAllStringSubmatch(clause, -1) {
				branch := m[1]
				switch strings.ToLower(branch) {
				case "git", "scm", "webhook", "gitea", "github", "gitlab":
					continue
				}
				if !validRef(branch) || result != "" && result != branch {
					return ""
				}
				result, found = branch, true
			}
			if found {
				break
			}
		}
	}
	return result
}

func (turn *chatTurn) rememberAnalysis(repo string, analysis agentRepository) {
	if turn.analyzed == nil {
		turn.analyzed = map[string]agentRepository{}
	}
	// The caller clears transport credentials before storing a snapshot.
	turn.analyzed[repo] = analysis
	if analysis.branch == "" {
		// A commit-specific analysis supersedes earlier floating evidence.
		delete(turn.branchEvidence, repo)
		return
	}
	if turn.branchEvidence == nil {
		turn.branchEvidence = map[string]map[string]agentRepository{}
	}
	if turn.branchEvidence[repo] == nil {
		turn.branchEvidence[repo] = map[string]agentRepository{}
	}
	turn.branchEvidence[repo][analysis.branch] = analysis
}

func (turn *chatTurn) triggerEvidence(repo, branch string, ref object, single bool) (agentRepository, string, error) {
	latest := turn.analyzed[repo]
	if branch == "" && ref["kind"] == "BRANCH" {
		branch = field(ref, "value")
	}
	if single {
		if desired := draftNamedBranch(turn.text); desired != "" {
			if branch != "" && desired != branch {
				return latest, "", draftInputHint("触发分支与用户明确指定的分支不符。请使用指定分支，不要回退到默认分支。")
			}
			if branch == "" && turn.branchEvidence[repo][desired].sha != "" {
				branch = desired
			}
			if branch == "" && latest.branch != desired {
				return latest, "", draftInputHint("请先用 advise_project 的 branch 确认指定分支，或在规则中明确填写对应 ref。")
			}
		}
	}
	if branch != "" && latest.branch != "" {
		if observed, ok := turn.branchEvidence[repo][branch]; ok {
			return observed, branch, nil
		}
	} else if branch == "" && len(turn.branchEvidence[repo]) > 1 {
		return latest, "", draftInputHint("本轮分析了同一仓库的多个分支，请明确填写本规则要跟踪的分支 ref。")
	}
	return latest, branch, nil
}
