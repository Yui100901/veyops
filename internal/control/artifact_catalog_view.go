package control

import (
	"math"
	"path"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/deliveryexec"
)

var (
	catalogRunID         = regexp.MustCompile("(?i)^" + archiveUUID + "$")
	catalogImage         = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$")
	catalogDigest        = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
	catalogRegistryImage = regexp.MustCompile("^[a-zA-Z0-9._:/-]+@sha256:[a-f0-9]{64}$")
	catalogBuildImage    = regexp.MustCompile("^veyops-build/" + archiveUUID + "(/" + archiveUUID + ")?:[a-f0-9]{40,64}-" + archiveUUID + "$")
)

func catalogWorkspace(row, p object) bool {
	run := field(row, "graph_run_id")
	if row["run_status"] != "SUCCESS" || run == "" || row["artifact_type"] != "FILE" || row["artifact_kind"] != "DIRECTORY" ||
		row["lifecycle_state"] != "ACTIVE" || row["pruned_at"] != nil || row["temporary_root_id"] != nil ||
		p["kind"] != "DIRECTORY" || !targetDigest.MatchString(field(p, "sha256")) {
		return false
	}
	size, ok := p["sizeBytes"].(float64)
	if !ok || size < 0 || size > 1<<53-1 || math.Trunc(size) != size {
		return false
	}
	workspace := obj(p["workspace"])
	snapshot := workspace == nil && p["snapshotRunId"] == run && catalogRunID.MatchString(run) &&
		p["collection"] == "WORK_DIRECTORY" && p["sourceRelativePath"] == "." && p["snapshotMode"] == "FULL"
	if workspace["runId"] != run && !snapshot {
		return false
	}
	return row["storage_type"] == "REMOTE_FILE" && p["location"] == "SERVER_PATH" && field(p, "serverId") != "" && p["serverId"] == row["server_id"] ||
		row["storage_type"] == "LOCAL_FILE" && p["location"] == "BUILDER_PATH" && workspace != nil
}

func catalogDeployable(row, p object, hasArchiveKey bool) bool {
	storage := field(row, "storage_type")
	if row["lifecycle_state"] != "ACTIVE" || row["pruned_at"] != nil && storage != "REGISTRY_IMAGE" ||
		(row["task_status"] != "SUCCESS" && row["task_status"] != "PARTIAL_FAILED") {
		return false
	}
	size, _ := row["size_bytes"].(int64)
	archive := hasArchiveKey && targetDigest.MatchString(field(row, "checksum")) && size > 0 && size <= 1<<53-1
	if row["artifact_type"] == "FILE" {
		return p["location"] == "SERVER_PATH" || archive && storage == "LOCAL_FILE"
	}
	digest, key := field(row, "image_digest"), field(row, "storage_key")
	length, _ := row["compose_bytes"].(int64)
	if row["artifact_type"] != "DOCKER_IMAGE" || !catalogDigest.MatchString(digest) ||
		field(row, "managed_compose") == "" && (length <= 0 || length > 256*1024 || !targetDigest.MatchString(field(row, "compose_checksum"))) {
		return false
	}
	if storage == "REGISTRY_IMAGE" {
		return catalogRegistryImage.MatchString(key) && strings.HasSuffix(key, "@"+digest)
	}
	if run := field(row, "graph_run_id"); storage == "LOCAL_IMAGE" && archive && run != "" && strings.HasSuffix(key, ":run-"+run) && catalogImage.MatchString(key) {
		return true
	}
	if storage == "REMOTE_IMAGE" && p["kind"] == "DOCKER_IMAGE" && p["location"] == "DOCKER_ENGINE" && p["owner"] == "EXTERNAL" {
		return row["graph_run_id"] != nil && row["server_id"] != nil && p["serverId"] == row["server_id"] &&
			field(p, "engineId") != "" && field(p, "hostKeyFingerprint") != "" && field(p, "platform") != "" &&
			p["imageId"] == digest && p["imageReference"] == key && catalogImage.MatchString(key)
	}
	return (storage == "LOCAL_IMAGE" || storage == "REMOTE_IMAGE") && catalogBuildImage.MatchString(key) &&
		(archive || p["location"] == "DOCKER_ENGINE" && field(row, "server_id") != "")
}

// Never serialize the task payload or graph inputs. Only their historical
// selection, source event and environment summary belong in the response.
func catalogContext(out, row object) error {
	inputs, err := parseObject(row["inputs_json"])
	if err != nil {
		return err
	}
	if set := obj(inputs["environmentSet"]); set != nil {
		out["environmentSet"] = selectFields(set, "id", "name", "revision")
	}
	trigger := obj(inputs["trigger"])
	switch trigger["eventId"] {
	case nil, "", false, float64(0):
	default:
		event := object{}
		for _, key := range []string{"eventId", "repositoryId", "commitSha", "ref", "triggeredAt"} {
			switch trigger[key].(type) {
			case string, float64:
				event[key] = trigger[key]
			}
		}
		out["sourceEvent"] = event
	}
	payload, err := parseObject(row["payload_json"])
	if err != nil {
		return err
	}
	if targets := items(payload["targets"]); len(targets) > 0 {
		ids := make([]any, len(targets))
		for i, target := range targets {
			ids[i] = at(target, "id")
		}
		selection := selectFields(payload, "strategy", "maxParallel", "failurePolicy")
		selection["serverIds"], selection["groupIds"] = ids, []string{}
		out["targetSelection"] = selection
	} else if row["selection_json"] != nil {
		selection, err := parseObject(row["selection_json"])
		if err != nil {
			return err
		}
		out["targetSelection"] = selectFields(selection, "serverIds", "groupIds", "strategy", "maxParallel", "failurePolicy")
	}
	catalogImageContext(out, row, payload)
	return nil
}

func catalogImageContext(out, row, payload object) {
	name := row["artifact_name"]
	definition := obj(at(payload, "pipeline", "definition"))
	declaration := findObject(items(definition["artifacts"]), "name", name)
	plan := obj(at(payload, "simplifiedAction", "plan"))
	image := findObject(items(at(plan, "finish", "images")), "name", name)
	if row["artifact_type"] == "DOCKER_IMAGE" {
		if name != nil && name != "" {
			if ref := firstValue(image["reference"], declaration["imageReference"]); ref != nil {
				out["sourceImageReference"] = ref
			}
		}
		if row["node_type"] == "REGISTER_ARTIFACT" || field(out, "sourceImageReference") != "" {
			out["imageOrigin"] = "REGISTERED_IMAGE"
		} else if sources, _ := out["sources"].([]object); len(sources) > 0 {
			out["imageOrigin"] = "BUILD"
		}
	}
	checksum := field(row, "compose_checksum")
	if checksum == "" {
		return
	}
	template := object{"source": "ARCHIVE", "checksum": checksum}
	release := obj(plan["release"])
	releaseImage := name != nil && at(release, "image", "name") == name || findObject(items(release["images"]), "name", name) != nil
	linked := field(image, "composeArtifactDefinitionId")
	if releaseImage && release["composeArtifactDefinitionId"] != nil {
		linked = field(release, "composeArtifactDefinitionId")
	}
	if id := field(row, "compose_artifact_id"); id != "" {
		template["artifactId"] = id
		if linked != "" {
			if file := at(plan, "composeArtifacts", linked, "relativePath"); file != nil {
				template["path"] = file
			}
		}
	}
	if template["path"] == nil {
		if file, _ := firstValue(declaration["composeFilePath"], definition["composeFilePath"]).(string); file != "" {
			template["path"] = path.Join(field(definition, "repoPath"), file)
		} else if file, ok := release["workspaceComposePath"]; releaseImage && ok {
			template["path"] = file
		}
	}
	out["composeTemplate"] = template
}

func artifactView(r object, sources []object) (object, error) {
	p, err := parseObject(r["physical_json"])
	if err != nil {
		return nil, err
	}
	service := r["service_id"]
	if service == deliveryexec.GraphScopeID("unscoped-artifacts", field(r, "project_id")) {
		service = nil
	}
	status := firstValue(r["verification_status"], "NOT_CHECKED")
	archive := isManagedRetentionArchive(r)
	named := field(r, "artifact_definition_id") != ""
	namedInput := named && r["physical_json"] != nil && r["lifecycle_state"] == "ACTIVE" &&
		r["pruned_at"] == nil && r["archive_deleted_at"] == nil && r["temporary_root_id"] == nil &&
		(status == "NOT_CHECKED" || status == "AVAILABLE")
	out := object{
		"id":                    r["id"],
		"artifactId":            firstValue(r["logical_artifact_id"], r["id"]),
		"instanceId":            r["id"],
		"artifactDefinitionId":  r["artifact_definition_id"],
		"lifecycleState":        r["lifecycle_state"],
		"verificationStatus":    status,
		"verificationReason":    r["verification_reason"],
		"verifiedAt":            r["verified_at"],
		"temporary":             field(r, "temporary_root_id") != "",
		"workspaceReusable":     status != "MISSING" && status != "CHANGED" && status != "UNVERIFIABLE" && catalogWorkspace(r, p),
		"namedInputAvailable":   namedInput,
		"projectId":             r["project_id"],
		"serviceId":             service,
		"pipelineRunId":         r["pipeline_run_id"],
		"taskId":                r["task_id"],
		"pipelineId":            r["pipeline_id"],
		"pipelineVersion":       r["pipeline_version"],
		"environmentId":         r["environment_id"],
		"targetId":              r["target_id"],
		"environmentSet":        nil,
		"deployable":            (named || service != nil) && catalogDeployable(r, p, archive),
		"artifactType":          r["artifact_type"],
		"name":                  r["artifact_name"],
		"displayName":           r["display_name"],
		"slug":                  r["slug"],
		"kind":                  firstValue(r["artifact_kind"], r["artifact_type"]),
		"graphRunId":            r["graph_run_id"],
		"graphNodeRunId":        r["graph_node_run_id"],
		"graphNodeId":           r["node_id"],
		"graphVersion":          r["graph_version"],
		"graphFlowName":         r["flow_name"],
		"graphNodeName":         r["node_name"],
		"storageType":           r["storage_type"],
		"storageKey":            r["storage_key"],
		"downloadAvailable":     r["pruned_at"] == nil && archive,
		"pinnedAt":              r["pinned_at"],
		"prunedAt":              r["pruned_at"],
		"archiveDeletedAt":      r["archive_deleted_at"],
		"archiveImageId":        r["archive_image_id"],
		"archiveImagePlatform":  r["archive_image_platform"],
		"serverId":              r["server_id"],
		"imageRepository":       r["image_repository"],
		"imageTag":              r["image_tag"],
		"imageDigest":           r["image_digest"],
		"imageId":               r["built_image_id"],
		"rebuiltFromArtifactId": r["rebuilt_from_artifact_id"],
		"rebuiltFromImageId":    r["rebuilt_from_image_id"],
		"checksum":              r["checksum"],
		"sizeBytes":             r["size_bytes"],
		"sourceCommit":          r["source_commit"],
		"createdAt":             r["created_at"],
	}
	if r["storage_type"] == "LOCAL_IMAGE" || r["storage_type"] == "REMOTE_IMAGE" {
		out["imageId"] = firstValue(r["built_image_id"], r["image_digest"])
		out["imageDigest"] = nil
	}
	if platform := firstValue(r["built_image_platform"], r["archive_image_platform"], p["platform"]); platform != nil {
		out["imagePlatform"] = platform
	}
	if p != nil {
		delete(p, "ownerToken")
		delete(p, "hostKeyFingerprint")
		out["physical"] = p
		if published, ok := p["publishedImage"]; ok {
			out["publishedImage"] = published
		}
	}
	if sources != nil {
		out["sources"] = sources
	}
	if err := catalogContext(out, r); err != nil {
		return nil, err
	}
	return out, nil
}
