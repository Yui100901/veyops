package control

import (
	"database/sql"
	"errors"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (a *API) artifactCatalogRoutes(r chi.Router) {
	a.route(r, "GET", "artifacts", 200, signed, artifactCatalog("list"))
	a.route(r, "GET", "artifacts/choices", 200, signed, artifactCatalog("choices"))
	a.route(r, "GET", "artifacts/{id}", 200, signed, artifactCatalog("detail"))
	a.direct(r, "POST", "artifacts/{id}/check-selection", 201, operator, (*request).checkArtifactSelection)
	a.direct(r, "POST", "artifacts/{id}/verify", 201, operator, (*request).verifyArtifacts)
}

// Read the cursor, instances and source manifests from one snapshot. A concurrent
// cleanup must not change eligibility in the middle of a choices scan.
func artifactCatalog(view string) action {
	return signedSnapshot(func(q *request) (any, error) {
		if view == "detail" {
			return q.artifactDetail()
		}
		f, err := parseArtifactFilters(q.URL.Query(), view)
		if err != nil {
			return nil, err
		}
		if view == "choices" {
			return q.artifactChoices(f)
		}
		return q.artifactPage(f, false)
	})
}

func (q *request) artifactDetail() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var project, logical string
	err = q.row("select project_id,coalesce(logical_artifact_id,id) from artifacts where id=? or logical_artifact_id=? limit 1", id, id).Scan(&project, &logical)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "产物不存在")
	}
	if err != nil {
		return nil, err
	}
	f := artifactFilters{values: url.Values{"projectId": {project}, "recordId": {logical}}, limit: 200}
	rows, err := q.artifactPage(f, true)
	if err != nil {
		return nil, err
	}
	return object{"artifactId": logical, "instances": rows}, nil
}

func (q *request) artifactChoices(f artifactFilters) (any, error) {
	limit := f.limit
	f.limit = 200
	flag := map[string]string{"WORKSPACE": "workspaceReusable", "NAMED": "namedInputAvailable", "DEPLOY": "deployable"}[f.purpose]
	out := make([]object, 0, limit)
	// Physical identity and legacy metadata cannot be checked in SQL alone.
	// Keep scanning until another eligible result proves a next page exists.
	for {
		rows, err := q.artifactPage(f, false)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row[flag] != true {
				continue
			}
			if len(out) == limit {
				return object{"items": out, "nextCursor": out[limit-1]["id"]}, nil
			}
			out = append(out, row)
		}
		if len(rows) < f.limit {
			return object{"items": out, "nextCursor": nil}, nil
		}
		f.cursor = field(rows[len(rows)-1], "id")
	}
}

const artifactCatalogQuery = `select
	a.id,a.logical_artifact_id,a.artifact_definition_id,a.lifecycle_state,a.temporary_root_id,
	a.verification_status,a.verification_reason,a.verified_at,a.project_id,a.service_id,
	a.pipeline_run_id,a.artifact_type,a.artifact_name,a.artifact_kind,a.graph_run_id,a.graph_node_run_id,
	a.storage_type,a.storage_key,a.archive_key,a.pinned_at,a.pruned_at,a.archive_deleted_at,
	a.archive_image_id,a.archive_image_platform,a.server_id,a.image_repository,a.image_tag,a.image_digest,
	a.built_image_id,a.rebuilt_from_artifact_id,a.rebuilt_from_image_id,a.built_image_platform,
	a.checksum,a.size_bytes,a.source_commit,a.created_at,a.source_manifest,
	a.compose_artifact_id,a.compose_checksum,octet_length(a.compose_yaml) as compose_bytes,
	nullif(a.physical_json,'') as physical_json,d.name as display_name,d.slug,
	p.pipeline_id,p.task_id,v.version as pipeline_version,p.environment_id,p.target_id,
	nullif(p.target_selection_json,'') as selection_json,nullif(t.payload_json,'') as payload_json,
	t.status as task_status,f.version as graph_version,f.flow_name,nullif(f.inputs_json,'') as inputs_json,
	f.status as run_status,n.name as node_name,n.node_type,n.node_id,
	(select c.checksum from service_compose_templates c where c.service_id=a.service_id
		and c.environment_id=p.environment_id order by c.version desc limit 1) as managed_compose
	from artifacts a
	left join project_artifact_definitions d on d.id=a.artifact_definition_id and d.project_id=a.project_id
	left join pipeline_runs p on p.id=a.pipeline_run_id
	left join pipeline_versions v on v.id=p.pipeline_version_id
	left join tasks t on t.id=p.task_id
	left join execution_flow_runs f on f.id=a.graph_run_id and f.project_id=a.project_id
	left join execution_node_runs n on n.id=a.graph_node_run_id and n.run_id=f.id
	where 1=1`

func (q *request) artifactPage(f artifactFilters, includeTemporary bool) ([]object, error) {
	query := artifactCatalogQuery
	var args []any
	if !includeTemporary {
		query += " and a.temporary_root_id is null"
	}
	if f.purpose != "" {
		query += " and a.lifecycle_state='ACTIVE' and a.pruned_at is null and coalesce(a.verification_status,'NOT_CHECKED') in ('AVAILABLE','NOT_CHECKED')"
		switch f.purpose {
		case "NAMED":
			query += " and a.artifact_definition_id is not null and a.physical_json is not null and a.archive_deleted_at is null"
		case "WORKSPACE":
			query += " and f.status='SUCCESS' and a.artifact_kind='DIRECTORY'"
		case "DEPLOY":
			query += " and t.status in ('SUCCESS','PARTIAL_FAILED')"
		}
	}
	for _, filter := range [][2]string{
		{"projectId", "a.project_id"}, {"pipelineRunId", "a.pipeline_run_id"}, {"graphRunId", "a.graph_run_id"},
		{"taskId", "p.task_id"}, {"artifactDefinitionId", "a.artifact_definition_id"}, {"environmentId", "p.environment_id"},
		{"environmentSetId", "a.environment_set_id"}, {"serverId", "a.server_id"},
		{"kind", "coalesce(a.artifact_kind,a.artifact_type)"}, {"verificationStatus", "coalesce(a.verification_status,'NOT_CHECKED')"},
	} {
		if value := f.values.Get(filter[0]); value != "" {
			query += " and " + filter[1] + "=?"
			args = append(args, value)
		}
	}
	if record := f.values.Get("recordId"); record != "" {
		query += " and (a.id=? or a.logical_artifact_id=?)"
		args = append(args, record, record)
	}
	if f.service != "" {
		query += " and ((a.artifact_definition_id is null and a.service_id=?) or " + definitionServiceScope + ")"
		args = append(args, f.service, f.service)
	}
	if f.values.Has("unclassified") {
		query += " and a.artifact_definition_id is null"
	}
	if f.term != "" {
		needle := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(f.term)) + "%"
		var text []string
		for _, col := range []string{"a.id", "a.logical_artifact_id", "a.graph_run_id", "a.pipeline_run_id", "f.flow_name", "a.source_commit", "a.image_tag", "a.image_digest"} {
			text = append(text, "lower("+col+") like ? escape '!'")
			args = append(args, needle)
		}
		query += " and (" + strings.Join(text, " or ") + ")"
	}
	repo, ref, commit := f.values.Get("repositoryId"), f.values.Get("ref"), f.values.Get("commitSha")
	if commit == "" {
		commit = f.values.Get("commit")
	}
	if repo != "" || ref != "" || commit != "" {
		query += " and (exists(select 1 from artifact_sources s where s.artifact_id=a.id"
		if repo != "" {
			query += " and s.repository_id=?"
			args = append(args, repo)
		}
		if ref != "" {
			query += " and s.git_ref=?"
			args = append(args, ref)
		}
		pattern := strings.ToLower(commit) + "%"
		if commit != "" {
			query += " and s.commit_sha like ?"
			args = append(args, pattern)
		}
		query += ")"
		if repo == "" && ref == "" {
			query += " or (a.source_manifest is null and a.source_commit like ?)"
			args = append(args, pattern)
		}
		query += ")"
	}
	if f.cursor != "" {
		var created int64
		err := q.row("select created_at from artifacts where id=?", f.cursor).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(400, "无效的产物分页位置")
		}
		if err != nil {
			return nil, err
		}
		query += " and (a.created_at<? or (a.created_at=? and a.id<?))"
		args = append(args, created, created, f.cursor)
	}
	rows, err := q.rows(query+" order by a.created_at desc,a.id desc limit ?", append(args, f.limit)...)
	if err != nil {
		return nil, err
	}
	sources, err := q.artifactSources(rows)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		rows[i], err = artifactView(row, sources[field(row, "id")])
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// A recorded, empty source manifest is distinct from an old build without one.
func (q *request) artifactSources(rows []object) (map[string][]object, error) {
	out := map[string][]object{}
	var ids []string
	for _, row := range rows {
		if row["source_manifest"] == int64(1) {
			id := field(row, "id")
			ids = append(ids, id)
			out[id] = []object{}
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	origins, err := q.rows(`select artifact_id,repository_id,commit_sha,git_ref,commit_subject,workspace_run_id,workspace_node_run_id,path
		from artifact_sources where artifact_id in (`+q.listParam()+") order by position", encode(ids))
	if err != nil {
		return nil, err
	}
	for _, src := range origins {
		if field(src, "repository_id") == "" || field(src, "commit_sha") == "" {
			continue
		}
		v := object{"repositoryId": src["repository_id"], "commitSha": src["commit_sha"]}
		for dest, key := range map[string]string{"ref": "git_ref", "subject": "commit_subject", "path": "path"} {
			if src[key] != nil {
				v[dest] = src[key]
			}
		}
		if field(src, "workspace_run_id") != "" && field(src, "workspace_node_run_id") != "" {
			v["workspace"] = object{"runId": src["workspace_run_id"], "nodeRunId": src["workspace_node_run_id"]}
		}
		id := field(src, "artifact_id")
		out[id] = append(out[id], v)
	}
	return out, nil
}
