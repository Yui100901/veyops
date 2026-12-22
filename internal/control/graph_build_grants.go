package control

import (
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// Automatic jobs cannot inherit a manual secret layer. A grant belongs to
// the admin-reviewed trigger and never becomes a free-form graph field.
func (q *request) buildAccess(r *graphRule, flow, meta object, ids []string, targets any, plans []*controlRunPlan, commit bool) (*taskworker.BuildAccess, error) {
	entries := items(r.cfg["buildGrants"])
	if len(entries) == 0 {
		return nil, nil
	}
	var current bool
	if err := q.row("select exists(select 1 from execution_graphs where project_id=? and id=? and published_version=?)", r.project, r.graph, r.version).Scan(&current); err != nil {
		return nil, err
	}
	if !current {
		return nil, reject(409, "执行图发布版本已变化，请重新预检构建凭据")
	}
	nodes := items(flow["nodes"])
	start := obj(findObject(nodes, "type", "START")["start"])
	sources := items(start["sources"])
	if len(entries) > 12 || r.version < 1 || len(sources) != 1 || at(sources[0], "ref", "kind") != "BRANCH" || r.cfg["tagPattern"] != nil || at(r.cfg, "pushFilter", "branches") != nil || r.cfg["refPrefix"] != nil || r.cfg["webhookProtocol"] == "BEARER" || at(r.cfg, "parameterMappings", "workspaceArtifactId") != nil || start["workspaceRebuild"] == true {
		return nil, reject(400, "构建凭据需要已发布入口和单一明确的受信任分支，禁止标签、历史目录或无签名推送")
	}
	repo, ref := field(obj(sources[0]), "repositoryId"), "refs/heads/"+field(obj(at(sources[0], "ref")), "value")
	if r.cfg["ref"] != nil && r.cfg["ref"] != ref || r.cfg["repositoryId"] != nil && r.cfg["repositoryId"] != repo {
		return nil, reject(403, "触发规则与受信任的仓库或分支不一致")
	}
	if meta["ref"] != nil && meta["ref"] != ref || meta["repositoryId"] != nil && meta["repositoryId"] != repo {
		return nil, reject(403, "事件不在构建凭据授权分支内")
	}
	if len(ids) == 0 || len(ids) != len(plans) {
		return nil, reject(409, "请核对构建凭据目标")
	}
	row, err := q.repoState(r.project, repo)
	if err != nil {
		return nil, err
	}
	a := &taskworker.BuildAccess{Project: r.project, Flow: r.flow, Version: r.version, Trigger: r.kind, Definition: graphFactFlowHash(flow), Repository: repo, Ref: ref, Targets: ids, TargetHash: runledger.Hash([]any{targets, triggerRepositoryBinding(row), r.actor})}
	for _, p := range plans {
		policy, err := q.matchProductionBoundary(r.project, r.flow, p.server)
		if err != nil {
			return nil, err
		}
		if policy.EnvironmentID != "" {
			return nil, reject(403, "受保护的发布目标禁止自动构建凭据授权")
		}
		if commit {
			bound := items(at(p.snapshot, "simplified", "sources"))
			if len(bound) != 1 || at(bound[0], "source", "repositoryId") != repo || at(bound[0], "source", "ref") != ref || !objectID.MatchString(field(obj(at(bound[0], "source")), "commitSha")) {
				return nil, reject(403, "检出来源不在构建凭据授权范围内")
			}
		}
	}
	keys := map[string]bool{}
	files := map[string]int{}
	for _, v := range entries {
		entry := obj(v)
		if !known(entry, "credentialId", "key", "nodeId", "step", "delivery", "purpose") {
			return nil, reject(400, "构建凭据授权字段无效")
		}
		purpose, err := releaseNote(entry, "purpose", true)
		if err != nil {
			return nil, err
		}
		g := taskworker.BuildGrant{CredentialID: field(entry, "credentialId"), Key: field(entry, "key"), NodeID: field(entry, "nodeId"), Step: field(entry, "step"), Delivery: field(entry, "delivery"), Purpose: purpose}
		if !buildFilterID(g.CredentialID) || !variableName.MatchString(g.Key) || strings.HasPrefix(strings.ToUpper(g.Key), "VEYOPS_") || forbiddenBuildKey(g.Key) || g.CredentialID == r.cfg["credentialId"] || g.CredentialID == row["credential_id"] {
			return nil, reject(400, "请使用独立构建凭据和非保留变量名")
		}
		node := findObject(nodes, "id", g.NodeID)
		if !validBuildStep(node, g.Step) {
			return nil, reject(400, "授权须选择已发布入口的实际构建、安装、检查或命令步骤")
		}
		dest := g.NodeID + "/" + g.Step + "/"
		if keys[dest+g.Key] || findObject(items(start["parameters"]), "key", g.Key) != nil || at(plans[0].snapshot, "simplified", "environment", "variables", g.Key) != nil {
			return nil, reject(400, "构建凭据变量重复或会覆盖现有变量")
		}
		keys[dest+g.Key] = true
		err = q.row(`select c.type,c.nonce from credentials c where c.id=? and c.status='ACTIVE'
    and not exists(select 1 from servers s where s.credential_id=c.id)`, g.CredentialID).Scan(&g.Kind, &g.Nonce)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(409, "构建凭据已停用、不存在或正在用于服务器登录")
		}
		if err != nil {
			return nil, err
		}
		if !g.Valid() {
			return nil, reject(400, "凭据类型与使用方式不匹配，仓库和镜像推送请使用专用授权")
		}
		if g.Delivery == "FILE" || g.Delivery == "SSH_KEY_FILE" {
			files[dest]++
			if files[dest] > 6 {
				return nil, reject(400, "每个步骤最多使用 6 项临时文件")
			}
		}
		a.Rules = append(a.Rules, g)
	}
	if !r.reviewGrants && a.Digest() != r.cfg["buildApproval"] {
		return nil, reject(409, "构建凭据、版本、来源或目标已变化，请管理员重新预检并确认")
	}
	if r.reviewGrants {
		r.cfg["buildApproval"] = a.Digest()
		r.review = object{"repositoryId": repo, "ref": ref, "serverIds": ids, "version": r.version, "digest": a.Digest()}
	}
	return a, nil
}

func validBuildStep(node object, step string) bool {
	switch step {
	case "script":
		return (node["type"] == "SHELL" || node["type"] == "CHECK") && strings.TrimSpace(field(obj(node["shell"]), "command")) != ""
	case "install", "build":
		return node["type"] == "BUILD" && strings.TrimSpace(field(obj(node["build"]), step+"Command")) != ""
	}
	return false
}
func forbiddenBuildKey(k string) bool {
	return slices.Contains([]string{"PATH", "HOME", "SHELL", "USER", "BASH_ENV", "ENV", "IFS", "LD_PRELOAD", "LD_LIBRARY_PATH", "CDPATH", "TMPDIR", "GIT_ASKPASS", "SSH_AUTH_SOCK", "GIT_SSH_COMMAND", "__PROTO__", "CONSTRUCTOR", "PROTOTYPE"}, strings.ToUpper(k))
}
