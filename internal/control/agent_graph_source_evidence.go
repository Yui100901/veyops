package control

import (
	"regexp"
	"strings"
)

// A ref lookup on a second branch must not silently retarget a webhook.
// Use the user's single explicit branch as a consistency check, never as a
// source of repository permissions. Mixed or negative examples are ambiguous.
var namedBranch = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])(?:refs/heads/)?([A-Za-z0-9_][A-Za-z0-9_./-]{0,254})[ \t]*分支`)

func draftNamedBranch(text string) string {
	for _, s := range []string{"不要", "排除", "不包括", "例如", "比如", "以外", "除外", "而非", "不再", "其他分支", "示例"} {
		if strings.Contains(text, s) {
			return ""
		}
	}
	result := ""
	for _, m := range namedBranch.FindAllStringSubmatch(text, -1) {
		branch := m[1]
		switch strings.ToLower(branch) {
		case "git", "scm", "webhook", "gitea", "github", "gitlab":
			continue
		}
		if !validRef(branch) || result != "" && result != branch {
			return ""
		}
		result = branch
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
