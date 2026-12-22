package control

import (
	"maps"
	"slices"
)

// Historical runs also show inactive artifacts. Only image references, never
// the physical storage key of an archive, are part of this response.
func (q *request) graphRunArtifacts(project, run string) ([]object, error) {
	rows, err := q.rows(`select a.id,a.artifact_definition_id as "artifactDefinitionId",a.artifact_name as name,
		d.name as "displayName",a.artifact_kind as kind,a.checksum,a.image_digest as digest,
		a.source_commit as "commitSha",a.temporary_root_id,a.lifecycle_state as "lifecycleState",
		case when a.artifact_type='DOCKER_IMAGE' then a.storage_key end as "imageReference"
		from artifacts a left join project_artifact_definitions d on d.id=a.artifact_definition_id and d.project_id=a.project_id
		where a.project_id=? and a.graph_run_id=? order by a.artifact_name`, project, run)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		row["temporary"] = field(row, "temporary_root_id") != ""
		delete(row, "temporary_root_id")
		if row["imageReference"] == nil {
			delete(row, "imageReference")
		}
	}
	return rows, nil
}

func publicRunPlan(row, flow, plan object, nodes, artifacts []object) object {
	out := selectFields(plan, "scene", "resources", "dotenv", "environmentEntries", "finish", "pathArtifacts")
	placement := obj(plan["placement"])
	out["location"] = placement["location"]
	if placement["location"] == "PLATFORM" {
		return out
	}
	if placement["location"] == "TARGET" {
		out["serverId"], out["serverName"] = at(placement, "target", "id"), at(placement, "target", "name")
	}
	sources := []object{}
	for _, source := range items(plan["sources"]) {
		ref := publicGitSource(obj(at(source, "source")))
		if l := obj(ref["lfs"]); l != nil {
			l["complete"] = false
			for _, n := range nodes {
				if n["type"] == "CHECKOUT" {
					l["complete"] = n["status"] == "SUCCESS"
				}
			}
		}
		ref["id"], ref["path"] = at(source, "id"), at(source, "directory")
		sources = append(sources, ref)
	}
	out["sources"], out["artifacts"] = sources, artifacts
	if slices.ContainsFunc(items(flow["nodes"]), func(node any) bool {
		switch at(node, "type") {
		case "CHECKOUT", "SHELL", "CHECK", "BUILD":
			return true
		}
		return false
	}) {
		out["workspaceSource"] = object{"kind": "NEW"}
		if source := obj(plan["workspaceSource"]); source != nil {
			out["workspaceSource"] = selectFields(source, "kind", "artifactId", "runId", "createdAt", "sizeBytes", "serverId", "sources")
		}
	}
	out["workspacePath"] = row["workspace_path"]
	finish := obj(plan["finish"])
	maps.Copy(out, selectFields(finish, "workspaceRetention"))
	if retained := finish["workspaceRetention"]; retained != nil && retained != false && field(row, "workspace_path") != "" {
		switch {
		case row["workspace_cleaned_at"] != nil:
			out["workspaceState"] = "CLEANED"
		case row["workspace_cleanup_after"] != nil:
			out["workspaceState"] = "PENDING_CLEANUP"
		case terminalTask(field(row, "status")) || row["status"] == "SKIPPED":
			out["workspaceState"] = "RETAINED"
		}
	}
	for _, image := range items(finish["images"]) {
		if at(image, "source") != "REGISTRY" {
			out["imageTag"] = "run-" + field(row, "id")
			break
		}
	}
	if inputs := items(plan["artifactInputs"]); inputs != nil {
		exposed := make([]object, 0, len(inputs))
		for _, value := range inputs {
			input := obj(value)
			entry := selectFields(input, "key", "artifactDefinitionId", "kind", "name", "source", "artifactId", "sourceRunId", "sourceCommit", "legacyEnvironmentVariable")
			// Frozen inputs may predate explicit environment and parameter names.
			entry["environmentVariable"] = firstValue(input["environmentVariable"], "VEYOPS_ARTIFACT_"+field(input, "key"))
			key := field(input, "key")
			if input["key"] == nil {
				key = field(input, "artifactDefinitionId")
			}
			entry["parameterId"] = firstValue(input["parameterId"], "artifact:"+key)
			exposed = append(exposed, entry)
		}
		out["artifactInputs"] = exposed
	}
	if release := obj(plan["release"]); release != nil {
		out["release"] = publicRunRelease(release, nodes)
	}
	return out
}

func publicRunRelease(release object, nodes []object) object {
	out := selectFields(release, "serviceId", "serverIds", "artifactTransfer", "method", "image", "images")
	maps.Copy(out, selectFields(obj(release["profile"]), "artifactDefinitionId"))
	if path, ok := release["path"]; ok && path != "." {
		out["contentPath"] = path
	}
	if release["artifactId"] != nil {
		out["artifactId"] = release["artifactId"]
		return out
	}
	for _, node := range nodes {
		if node["nodeId"] != release["nodeId"] {
			continue
		}
		for _, target := range items(at(node, "output", "release", "targets")) {
			if artifact := field(obj(target), "artifactInstanceId"); artifact != "" {
				out["artifactId"] = artifact
				return out
			}
		}
	}
	return out
}
