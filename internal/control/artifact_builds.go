package control

import (
	"database/sql"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

type artifactFilters struct {
	values                         url.Values
	purpose                        string
	project, service, term, cursor string
	definitions                    []string
	limit                          int
}

func buildFilterID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && len(value) == 36 && (id == uuid.Nil || id == uuid.Max || id.Variant() == uuid.RFC4122 && id.Version() >= 1 && id.Version() <= 8)
}

// The Nest DTO coerces the query value with JavaScript Number before checking integer bounds.
var decimalBuildLimit = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func artifactBuildLimit(raw string) (int, bool) {
	value := strings.ToLower(strings.TrimSpace(strings.Trim(raw, "\uFEFF")))
	if strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0b") || strings.HasPrefix(value, "0o") {
		base := map[byte]int{'x': 16, 'b': 2, 'o': 8}[value[1]]
		n, err := strconv.ParseUint(value[2:], base, 8)
		return int(n), err == nil && n >= 1 && n <= 200
	}
	if !decimalBuildLimit.MatchString(value) {
		return 0, false
	}
	n, err := strconv.ParseFloat(value, 64)
	return int(n), err == nil && n >= 1 && n <= 200 && float64(int(n)) == n
}

func parseArtifactFilters(query url.Values, view string) (artifactFilters, error) {
	f := artifactFilters{values: query, project: query.Get("projectId"), service: query.Get("serviceId"), term: strings.TrimSpace(query.Get("q")), cursor: query.Get("cursor"), limit: 30}
	invalid := reject(400, "产物筛选条件无效")
	switch view {
	case "builds":
		invalid = reject(400, "构建筛选条件无效")
	case "list":
		f.limit = 200
	case "choices":
		f.purpose = query.Get("purpose")
		if !slices.Contains([]string{"DEPLOY", "WORKSPACE", "NAMED"}, f.purpose) {
			return f, invalid
		}
		if f.project == "" {
			return f, reject(400, "请选择项目")
		}
	}
	for key, values := range query {
		if key == "purpose" && view == "choices" && len(values) == 1 {
			continue
		}
		if key == "definitions" && view == "builds" {
			f.definitions = values
			if len(values) == 1 {
				f.definitions = strings.Split(values[0], ",")
			}
			if len(f.definitions) > 100 || slices.ContainsFunc(f.definitions, func(v string) bool { return !buildFilterID(v) }) {
				return f, invalid
			}
			continue
		}
		if len(values) != 1 {
			return f, invalid
		}
		v := values[0]
		switch key {
		case "projectId", "serviceId", "environmentId", "repositoryId", "recordId", "pipelineRunId", "taskId", "graphRunId", "artifactDefinitionId", "environmentSetId", "serverId", "cursor":
			if !buildFilterID(v) {
				return f, invalid
			}
		case "commit", "commitSha":
			if !approvalCommit.MatchString(v) {
				return f, invalid
			}
		case "q", "ref":
			maxLength := 200
			if key == "ref" {
				maxLength = 300
			}
			if !validText(v, 0, maxLength) {
				return f, invalid
			}
		case "kind":
			if !slices.Contains([]string{"FILE", "DIRECTORY", "DOCKER_IMAGE"}, v) {
				return f, invalid
			}
		case "verificationStatus":
			if !slices.Contains([]string{"NOT_CHECKED", "AVAILABLE", "MISSING", "CHANGED", "UNVERIFIABLE"}, v) {
				return f, invalid
			}
		case "unclassified":
			if v != "true" {
				return f, invalid
			}
		case "limit":
			n, ok := artifactBuildLimit(v)
			if !ok {
				return f, invalid
			}
			f.limit = n
		default:
			return f, invalid
		}
	}
	if view == "builds" && (f.project == "" || len(f.definitions) == 0) {
		return f, reject(400, "请选择项目和产物定义")
	}
	return f, nil
}

// A definition with no service associations is available to every active service in its project.
const definitionServiceScope = `exists(select 1 from project_artifact_definitions d
	join services s on s.id=? and s.project_id=d.project_id and s.archived_at is null
	where d.id=a.artifact_definition_id and d.project_id=a.project_id and
	(not exists(select 1 from project_artifact_definition_services l where l.artifact_definition_id=d.id)
	or exists(select 1 from project_artifact_definition_services l where l.artifact_definition_id=d.id and l.service_id=s.id)))`

func (q *request) artifactBuilds() (any, error) {
	f, err := parseArtifactFilters(q.URL.Query(), "builds")
	if err != nil {
		return nil, err
	}
	query := `select r.id,r.flow_name as name,r.created_at as "createdAt" from execution_flow_runs r
		where r.project_id=? and r.deleted_at is null and exists(select 1 from artifacts a where a.graph_run_id=r.id
		and a.project_id=r.project_id and a.temporary_root_id is null and a.artifact_definition_id in (` + q.listParam() + ")"
	args := []any{f.project, encode(f.definitions)}
	if f.service != "" {
		query += " and " + definitionServiceScope
		args = append(args, f.service)
	}
	query += ")"
	if f.term != "" {
		search := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(f.term)) + "%"
		query += " and (lower(r.id) like ? escape '!' or lower(r.flow_name) like ? escape '!')"
		args = append(args, search, search)
	}
	if f.cursor != "" {
		var at int64
		err = q.row("select created_at from execution_flow_runs where id=? and project_id=?", f.cursor, f.project).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(400, "构建分页位置已失效")
		}
		if err != nil {
			return nil, err
		}
		query += " and (r.created_at<? or (r.created_at=? and r.id<?))"
		args = append(args, at, at, f.cursor)
	}
	rows, err := q.rows(query+" order by r.created_at desc,r.id desc limit ?", append(args, f.limit+1)...)
	if err != nil {
		return nil, err
	}
	var cursor any
	if len(rows) > f.limit {
		rows = rows[:f.limit]
		cursor = rows[len(rows)-1]["id"]
	}
	return object{"items": rows, "nextCursor": cursor}, nil
}

func artifactReplicaIdentity(row object) (string, error) {
	if field(row, "physical_json") == "" {
		return "", nil
	}
	physical, err := parseObject(row["physical_json"])
	if err != nil {
		return "", err
	}
	kind := field(physical, "kind")
	if kind == "" || kind != field(row, "artifact_kind") {
		return "", nil
	}
	if kind == "DOCKER_IMAGE" {
		if field(physical, "imageId") == "" || field(physical, "platform") == "" || field(physical, "imageReference") == "" {
			return "", nil
		}
		return jsJSON([]any{kind, physical["imageId"], physical["platform"], physical["imageReference"]}), nil
	}
	if _, present := physical["sizeBytes"]; !present || field(physical, "sha256") == "" {
		return "", nil
	}
	return jsJSON([]any{kind, physical["sha256"], physical["sizeBytes"], physical["fileName"]}), nil
}

func buildVersion(definition string, instances []object) (object, error) {
	if len(instances) == 0 {
		return object{"definitionId": definition, "reason": "MISSING"}, nil
	}
	first := instances[0]
	if len(instances) > 1 {
		identity, err := artifactReplicaIdentity(first)
		if err != nil {
			return nil, err
		}
		for _, row := range instances[1:] {
			if identity == "" || field(first, "logical_artifact_id") == "" || first["logical_artifact_id"] != row["logical_artifact_id"] {
				return object{"definitionId": definition, "reason": "AMBIGUOUS"}, nil
			}
			other, err := artifactReplicaIdentity(row)
			if err != nil {
				return nil, err
			}
			if other != identity {
				return object{"definitionId": definition, "reason": "AMBIGUOUS"}, nil
			}
		}
	}
	return object{"definitionId": definition, "instanceId": first["id"]}, nil
}

func (q *request) artifactBuildVersions() (any, error) {
	run, err := resourceParam(q, "runId")
	if err != nil {
		return nil, err
	}
	f, err := parseArtifactFilters(q.URL.Query(), "builds")
	if err != nil {
		return nil, err
	}
	var exists bool
	if err = q.row("select exists(select 1 from execution_flow_runs where id=? and project_id=? and deleted_at is null)", run, f.project).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, reject(404, "来源构建不存在")
	}
	query := `select a.id,a.artifact_definition_id,a.logical_artifact_id,a.physical_json,a.artifact_kind from artifacts a where a.project_id=?
		and a.graph_run_id=? and a.temporary_root_id is null and a.pruned_at is null and a.archive_deleted_at is null and a.lifecycle_state='ACTIVE'
		and a.physical_json is not null and (a.verification_status is null or a.verification_status in ('AVAILABLE','NOT_CHECKED'))
		and a.artifact_definition_id in (` + q.listParam() + ")"
	args := []any{f.project, run, encode(f.definitions)}
	if f.service != "" {
		query += " and " + definitionServiceScope
		args = append(args, f.service)
	}
	rows, err := q.rows(query+" order by a.created_at desc,a.id desc", args...)
	if err != nil {
		return nil, err
	}
	byDefinition := map[string][]object{}
	for _, row := range rows {
		id := field(row, "artifact_definition_id")
		byDefinition[id] = append(byDefinition[id], row)
	}
	result := make([]object, 0, len(f.definitions))
	for _, id := range f.definitions {
		v, err := buildVersion(id, byDefinition[id])
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, nil
}
