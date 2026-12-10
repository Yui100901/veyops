package catalog

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func (s Reader) headsSQL(byServer bool) string {
	record, run := `"record"."service_id"`, `"run"."service_id"`
	if byServer {
		record, run = `"record"."server_id"`, `"target"."server_id"`
	}
	return s.Bind(strings.NewReplacer("{{recordScope}}", record, "{{runScope}}", run).Replace(s.fragment("heads")), "services")
}

var secretInError = regexp.MustCompile(`(?i)((?:password|api[_-]?key|access[_-]?token|secret)\s*[=:]\s*)[^\s]+`)

// ServerDeliveries uses the same ranked evidence as the project dashboard. A
// failed newer attempt does not displace the last successfully activated release.
func (s Reader) ServerDeliveries(ctx context.Context, ids []string) ([]Row, error) {
	out := []Row{}
	if len(ids) == 0 {
		return out, nil
	}
	packedIDs, _ := json.Marshal(ids)
	rows, e := s.query(ctx, `select h.*,svc.name as "serviceName",p.id as "projectId",p.name as "projectName",e.name as "environmentName",
 r.release_version as "releaseVersion",b.task_id as "buildTaskId",a.graph_run_id as "buildRunId",a.id as "artifactInstanceId",coalesce(a.logical_artifact_id,a.id) as "artifactId",coalesce(d.name,a.artifact_name) as "artifactName",coalesce(a.source_commit,rel.commit_sha) as "commitSha",n.run_id as "releaseRunId",n.node_id as "releaseNodeId"
 from (`+s.headsSQL(true)+`) h join services svc on svc.id=h."serviceId" and svc.archived_at is null join projects p on p.id=svc.project_id and p.deleted_at is null left join environments e on e.id=h."environmentId"
 left join deployment_records r on r.id=h."deploymentRecordId" left join pipeline_runs rel on rel.id=r.pipeline_run_id left join artifacts a on a.id=r.artifact_id left join project_artifact_definitions d on d.id=a.artifact_definition_id and d.project_id=a.project_id left join pipeline_runs b on b.id=a.pipeline_run_id left join execution_node_runs n on n.task_id=h."releaseTaskId"`, string(packedIDs))
	if e != nil {
		return nil, e
	}
	sources := map[string][]Row{}
	instances := map[string]bool{}
	for _, row := range rows {
		if id := str(row["artifactInstanceId"]); id != "" {
			instances[id] = true
		}
	}
	if len(instances) > 0 {
		var keys []string
		for k := range instances {
			keys = append(keys, k)
		}
		raw, _ := json.Marshal(keys)
		found, e := s.query(ctx, s.Bind(`select a.artifact_id as instance,a.repository_id as "repositoryId",r.name as "repositoryName",a.commit_sha as "commitSha",a.git_ref as ref from artifact_sources a left join repositories r on r.id=a.repository_id where a.artifact_id in(select value from `+s.values("@ids")+`) order by a.position`, "ids"), string(raw))
		if e != nil {
			return nil, e
		}
		for _, v := range found {
			id := str(v["instance"])
			delete(v, "instance")
			sources[id] = append(sources[id], v)
		}
	}
	by := map[[3]string]Row{}
	for _, r := range rows {
		k := [3]string{str(r["serviceId"]), str(r["serverId"]), str(r["scopeKey"])}
		head := by[k]
		if head == nil {
			head = Row{}
			for _, f := range []string{"serviceId", "serverId", "serverName", "environmentId", "scopeKey", "projectId", "projectName", "serviceName"} {
				head[f] = r[f]
			}
			by[k] = head
			var scope []any
			if json.Unmarshal([]byte(k[2]), &scope) == nil && len(scope) >= 5 {
				m, _ := scope[3].(string)
				loc, ok := scope[4].(string)
				if ok && (m == "COMPOSE" || m == "FILE") {
					head["method"], head["location"] = m, loc
				}
			}
		}
		detail := maps.Clone(r)
		for _, f := range []string{"rank", "kind", "queuedAt", "serviceId", "serverId", "serverName", "scopeKey", "serviceName", "projectId", "projectName"} {
			delete(detail, f)
		}
		detail["startedAt"] = first(r["startedAt"], r["queuedAt"])
		detail["phase"] = "RELEASE"
		if r["deploymentRecordId"] == nil {
			detail["phase"] = "PREPARE"
			for _, f := range []string{"releaseVersion", "buildTaskId", "buildRunId", "artifactInstanceId", "artifactId", "artifactName", "commitSha"} {
				delete(detail, f)
			}
		}
		if detail["releaseRunId"] == nil {
			delete(detail, "releaseRunId")
			delete(detail, "releaseNodeId")
		}
		if detail["artifactId"] == nil {
			delete(detail, "artifactId")
		}
		detail["sources"] = list(sources, str(r["artifactInstanceId"]))
		detail["errorSummary"] = nil
		if r["kind"] == "CURRENT" {
			head["current"] = detail
		} else {
			head["latestAttempt"] = detail
			if msg := str(r["errorSummary"]); msg != "" {
				clean := []rune(secretInError.ReplaceAllString(msg, "${1}[REDACTED]"))
				detail["errorSummary"] = string(clean[:min(len(clean), 1000)])
			}
		}
	}
	for _, h := range by {
		if h["current"] != nil && h["latestAttempt"] != nil {
			out = append(out, h)
		}
	}
	cmp := collate.New(language.English)
	sort.Slice(out, func(i, j int) bool {
		for _, f := range []string{"serverName", "scopeKey", "serviceId", "serverId"} {
			if n := cmp.CompareString(str(out[i][f]), str(out[j][f])); n != 0 {
				return n < 0
			}
		}
		return false
	})
	return out, nil
}
