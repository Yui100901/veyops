package control

import (
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/gitcheckout"
	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/targetgit"
	"github.com/Yui100901/veyops/internal/transport"
)

// Pin every child using its own registered project repository and revision.
// Keep credentials, host keys and the target allow-list out of previews.
func (q *request) graphGitAccess(flow, row object) (object, []string, error) {
	access := object{"clone_url": row["clone_url"], "credential_id": row["credential_id"]}
	var servers []string
	if gitssh.Valid(field(row, "clone_url")) {
		remote, e := q.repositoryRemote(row)
		if e != nil {
			return nil, nil, graphGitIssue(flow, "Git SSH 仓库需要绑定独立且有效的只读部署密钥")
		}
		servers = remote.SSH.Servers()
	} else if row["credential_id"] != nil && (row["credential_status"] != "ACTIVE" || !slices.Contains([]string{"GIT_PASSWORD", "GIT_TOKEN", "USERNAME_PASSWORD"}, field(row, "credential_type")) || field(row, "current_nonce") == "") {
		return nil, nil, graphGitIssue(flow, "仓库访问凭据已停用或类型不匹配")
	}
	if row["credential_id"] != nil {
		access["credentialNonce"] = row["current_nonce"]
	}
	return access, servers, nil
}

func (q *request) bindGraphModules(project string, flow, declared, binding object) error {
	modules, ok := gitcheckout.Modules(declared)
	if !ok {
		return graphGitIssue(flow, "请检查子模块路径和独立的项目仓库绑定")
	}
	source := obj(binding["source"])
	var children []any
	for _, m := range modules {
		row, err := q.repoState(project, m.RepositoryID)
		if err != nil {
			return graphGitIssue(flow, "子模块仓库不可用或不属于当前项目")
		}
		access, allowed, err := q.graphGitAccess(flow, row)
		if err != nil {
			return err
		}
		if access["clone_url"] == at(source, "access", "clone_url") || access["credential_id"] != nil && access["credential_id"] == at(source, "access", "credential_id") {
			return graphGitIssue(flow, "请单独登记子模块仓库和读取凭据，不能沿用主仓凭据")
		}
		if allowed != nil {
			if previous, ok := binding["gitServers"].([]string); ok {
				allowed = slices.DeleteFunc(allowed, func(id string) bool { return !slices.Contains(previous, id) })
			}
			if len(allowed) == 0 {
				return graphGitIssue(flow, "主仓与子仓的 Git SSH 授权没有共同执行机")
			}
			binding["gitServers"] = allowed
		}
		children = append(children, object{"path": m.Path, "repositoryId": m.RepositoryID, "access": access})
	}
	if len(children) > 0 {
		source["submodules"] = children
	}
	return nil
}

// Repeat permission, host and credential checks after every potentially
// blocking metadata call, before letting another repository see a request.
func (q *request) gitProbeRemote(in graphStart, t sshTarget, binding string, src object) (gitmetadata.Repository, error) {
	var remote gitmetadata.Repository
	if in.triggerType == "" {
		if err := q.authorize(operator, false); err != nil {
			return remote, err
		}
	} else if err := q.checkTriggerProbe(in, t.ID, t.Nonce); err != nil {
		return remote, err
	}
	current, err := q.graphTargets([]string{t.ID})
	if err != nil || current[0] != t {
		return remote, reject(409, "目标服务器连接已变化")
	}
	access := obj(src["access"])
	row, err := q.repoState(in.project, field(src, "repositoryId"))
	if err != nil || row["clone_url"] != access["clone_url"] || row["credential_id"] != access["credential_id"] || row["current_nonce"] != access["credentialNonce"] || row["credential_id"] != nil && (row["credential_status"] != "ACTIVE" || q.api.Vault == nil) {
		return remote, reject(409, "仓库连接或凭据已变化")
	}
	if in.probeGuard != nil {
		if err := in.probeGuard(q, binding); err != nil {
			return remote, err
		}
	}
	remote, err = q.repositoryRemote(row)
	if err == nil && remote.SSH != nil && !remote.SSH.Allows(t.ID) {
		return remote, reject(403, "Git SSH 部署密钥未授权给该执行机")
	}
	return remote, err
}

func (q *request) pinGraphModules(client *transport.SSHClient, flow, src object, remote gitmetadata.Repository, probe func(object) (gitmetadata.Repository, error)) error {
	declared := items(src["submodules"])
	if len(declared) == 0 {
		return nil
	}
	addresses := map[string]string{}
	for _, entry := range declared {
		addresses[field(obj(entry), "path")] = field(obj(at(entry, "access")), "clone_url")
	}
	links, err := remote.Submodules(q.Context(), field(src, "commitSha"), addresses)
	if err != nil {
		return graphGitIssue(flow, "无法核对子模块。请检查主仓固定提交、.gitmodules 的绝对克隆地址与已授权仓库是否一致")
	}
	pinned := make([]any, 0, len(declared))
	for _, entry := range declared {
		child := maps.Clone(obj(entry))
		path := field(child, "path")
		r, err := probe(child)
		if err != nil {
			return err
		}
		v, err := targetgit.ResolveWithIdentity(client, r.URL, r.User, r.Password, "COMMIT", links[path], r.SSH)
		if err != nil || v.CommitSHA != links[path] {
			return graphGitIssue(flow, "执行机无法读取子模块 "+path+" 的固定提交，请核对独立读取权限和提交可达性")
		}
		child["commitSha"] = v.CommitSHA
		pinned = append(pinned, child)
	}
	src["submodules"] = pinned
	return nil
}

func publicGitSource(src object) object {
	result := selectFields(src, "repositoryId", "repositoryName", "commitSha", "ref", "branch", "tag")
	if l := publicLFS(src["lfs"]); l != nil {
		result["lfs"] = l
	}
	var modules []object
	for _, m := range items(src["submodules"]) {
		modules = append(modules, selectFields(obj(m), "path", "repositoryId", "commitSha"))
	}
	if len(modules) > 0 {
		result["submodules"] = modules
	}
	return result
}
