package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/deliveryexec"
)

func (q *request) rebuildWorkspace(project, id string) (artifactEvidence, []rebuildSource, error) {
	var e artifactEvidence
	var sources []rebuildSource
	rows, err := q.rows(`select a.*,r.status as run_status from artifacts a join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id where a.project_id=? and a.id=?`, project, id)
	if err != nil {
		return e, nil, err
	}
	invalid := reject(409, "请选择成功执行后保留的完整工作区")
	if len(rows) != 1 {
		return e, nil, invalid
	}
	e.Row = rows[0]
	e.Physical, err = parseObject(e.Row["physical_json"])
	if err != nil || !catalogWorkspace(e.Row, e.Physical) {
		return e, nil, invalid
	}
	if id := field(e.Physical, "serverId"); id != "" {
		hosts, err := q.sshTargets([]string{id})
		if err != nil {
			return e, nil, err
		}
		e.Host = hosts[0]
		if fp := field(e.Physical, "hostKeyFingerprint"); fp != "" && fp != e.Host.Fingerprint {
			return e, nil, reject(409, "工作区服务器指纹已变化")
		}
	}
	snap, err := q.artifactSources(rows)
	if err != nil {
		return e, nil, err
	}
	if err = json.Unmarshal([]byte(encode(snap[id])), &sources); err != nil {
		return e, nil, invalid
	}
	if sources == nil {
		sources = []rebuildSource{}
	}
	return e, sources, nil
}

func unchangedSources(old, new rebuildRecipe) bool {
	if old.ContextPath != new.ContextPath || old.Dockerfile != new.Dockerfile || old.WorkspaceArtifactID != new.WorkspaceArtifactID {
		return false
	}
	return slices.EqualFunc(old.Sources, new.Sources, func(a, b rebuildSource) bool {
		return a.RepositoryID == b.RepositoryID && a.CommitSHA == b.CommitSHA && a.Path == b.Path
	})
}

func (q *request) rebuildCommit(repo object, kind, revision string) (string, error) {
	bad := reject(400, "请指定存在的分支、标签或完整提交 SHA")
	switch kind {
	case "BRANCH", "TAG":
		if repo["credential_id"] != nil && q.api.Vault == nil {
			return "", reject(503, "Git 凭据不可用")
		}
		user, pass, err := q.checkoutAuth(repo)
		if err != nil {
			return "", err
		}
		refs, err := getRefs(q.Context(), field(repo, "clone_url"), user, pass)
		if err != nil {
			return "", err
		}
		if kind == "TAG" {
			if v := refs.commits[revision]; v != "" {
				return v, nil
			}
		} else {
			for _, b := range refs.Branches {
				if b.Name == revision {
					return b.SHA, nil
				}
			}
		}
	case "COMMIT", "":
		if objectID.MatchString(revision) {
			return revision, nil
		}
	}
	return "", bad
}

// Resolve symbolic refs once. Each later checkout uses the advertised immutable commit.
func (p *rebuildPlan) selectSources(q *request, v rebuildOptions, prev rebuildRecipe) error {
	if p.Mode == "WORKSPACE" {
		if v.RepositoryID != "" || v.Revision != "" || v.RevisionType != "" {
			return reject(400, "工作区重建不能指定 Git 版本")
		}
		id := v.WorkspaceID
		if id == "" {
			id = prev.WorkspaceArtifactID
		}
		workspace, src, err := q.rebuildWorkspace(p.ProjectID, id)
		if err != nil {
			return err
		}
		p.Recipe.WorkspaceArtifactID = id
		p.Recipe.WorkspaceRunID = field(workspace.Row, "graph_run_id")
		p.Recipe.Sources = src
		return nil
	}
	if v.WorkspaceID != "" {
		return reject(400, "Git 重建不能同时指定工作区")
	}
	src := slices.Clone(prev.Sources)
	if len(src) == 0 && v.RepositoryID != "" {
		src = []rebuildSource{{RepositoryID: v.RepositoryID, Path: "."}}
	}
	if len(src) == 0 || len(src) > 64 {
		return reject(400, "请选择项目仓库和版本")
	}
	if v.Revision == "" && (v.RevisionType != "" || v.RepositoryID != "") {
		return reject(400, "请指定 Git 版本")
	}
	if v.Revision != "" {
		match := -1
		for i, s := range src {
			if v.RepositoryID == "" || s.RepositoryID == v.RepositoryID {
				if match != -1 {
					return reject(400, "请指定唯一要更改的仓库")
				}
				match = i
			}
		}
		if match < 0 {
			return reject(400, "所选仓库不在历史配方中")
		}
		target := &src[match]
		repo, err := q.repoState(p.ProjectID, target.RepositoryID)
		if err != nil {
			return err
		}
		sha, err := q.rebuildCommit(repo, v.RevisionType, v.Revision)
		if err != nil {
			return err
		}
		target.Ref = v.Revision
		target.CommitSHA = sha
		target.Subject = ""
		target.Workspace = nil
		p.resolvedRef = repoRevision(repo)
	}
	var paths []string
	for i := range src {
		s := &src[i]
		if s.Path == "" {
			s.Path = "."
		}
		if !rebuildPath(s.Path) || !objectID.MatchString(s.CommitSHA) || !catalogRunID.MatchString(s.RepositoryID) {
			return reject(400, "历史检出目录或仓库提交无效")
		}
		path := strings.ToLower(s.Path) + "/"
		for _, other := range paths {
			if path == "./" || other == "./" || strings.HasPrefix(path, other) || strings.HasPrefix(other, path) {
				return reject(409, "历史仓库检出目录重叠")
			}
		}
		paths = append(paths, path)
	}
	p.Recipe.Sources = src
	return nil
}

type rebuildEnvironment struct {
	origin, definition, registry object
	repos                        []object
	workspace                    artifactEvidence
	host                         sshTarget
	credentials                  []string
	socket, key                  string
}

func repoRevision(r object) object {
	return selectFields(r, "id", "clone_url", "credential_id", "credential_status", "current_nonce", "updated_at")
}

func (p *rebuildPlan) resolve(q *request) (rebuildEnvironment, error) {
	var e rebuildEnvironment
	if err := q.project(p.ProjectID); err != nil {
		return e, err
	}
	var err error
	e.origin, err = q.rebuildOriginal(p.ProjectID, p.ArtifactID)
	if err != nil {
		return e, err
	}
	changed := reject(409, "镜像、项目资源、服务器或凭据已变化，请重新预览")
	if p.ServiceID != deliveryexec.GraphScopeID("unscoped-artifacts", p.ProjectID) {
		var ok bool
		if err = q.row("select exists(select 1 from services where project_id=? and id=? and archived_at is null)", p.ProjectID, p.ServiceID).Scan(&ok); err != nil {
			return e, err
		}
		if !ok {
			return e, changed
		}
	}
	if p.DefinitionID != "" {
		rows, err := q.rows("select id,slug,updated_at from project_artifact_definitions where project_id=? and id=? and kind='DOCKER_IMAGE'", p.ProjectID, p.DefinitionID)
		if err != nil {
			return e, err
		}
		if len(rows) != 1 {
			return e, changed
		}
		e.definition = rows[0]
	}
	add := func(id string) {
		if id != "" && !slices.Contains(e.credentials, id) {
			e.credentials = append(e.credentials, id)
		}
	}
	if p.ServerID != "" {
		if p.Recipe.Isolated {
			return e, reject(409, "隔离构建只能在原隔离引擎执行")
		}
		hosts, err := q.sshTargets([]string{p.ServerID})
		if err != nil {
			return e, err
		}
		e.host = hosts[0]
		e.socket = e.host.Socket
		add(e.host.CredentialID)
	} else {
		e.socket, err = rebuildSocket(p.Recipe.Isolated)
		if err != nil {
			return e, err
		}
	}
	if id := p.Recipe.RegistryID; id != "" {
		rows, err := q.rows(`select r.id,r.registry_url,r.credential_id,c.nonce,c.status from registries r left join credentials c on c.id=r.credential_id where r.id=?`, id)
		if err != nil {
			return e, err
		}
		if len(rows) != 1 || rows[0]["credential_id"] != nil && rows[0]["status"] != "ACTIVE" {
			return e, changed
		}
		e.registry = rows[0]
		add(field(e.registry, "credential_id"))
	}
	var workspacePin object
	switch p.Mode {
	case "WORKSPACE":
		w, src, err := q.rebuildWorkspace(p.ProjectID, p.Recipe.WorkspaceArtifactID)
		if err != nil {
			return e, err
		}
		if field(w.Row, "graph_run_id") != p.Recipe.WorkspaceRunID || selectionHash(src) != selectionHash(p.Recipe.Sources) {
			return e, changed
		}
		e.workspace = w
		add(w.Host.CredentialID)
		workspacePin = selectFields(w.Row, "id", "storage_type", "storage_key", "archive_key", "checksum", "size_bytes", "physical_json", "physical_key", "server_id", "graph_run_id")
	case "GIT":
		for _, s := range p.Recipe.Sources {
			repo, err := q.repoState(p.ProjectID, s.RepositoryID)
			if err != nil {
				return e, err
			}
			rev := repoRevision(repo)
			if p.resolvedRef != nil && rev["id"] == p.resolvedRef["id"] && selectionHash(rev) != selectionHash(p.resolvedRef) {
				return e, changed
			}
			if rev["credential_id"] != nil && (rev["credential_status"] != "ACTIVE" || q.api.Vault == nil) {
				return e, changed
			}
			e.repos = append(e.repos, rev)
			add(field(repo, "credential_id"))
		}
	default:
		return e, changed
	}
	e.key = selectionHash([]any{e.origin, e.definition, e.host, e.socket, e.registry, e.repos, workspacePin, e.workspace.Host})
	if p.Binding != "" && e.key != p.Binding {
		return e, changed
	}
	return e, nil
}
