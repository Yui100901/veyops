package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	"github.com/Yui100901/veyops/internal/taskworker"
)

// Reconstruct the bound declarations on every resume. A historical TS run
// lacking a Go command digest is never adopted by the standalone executor.
func (c *commandSet) bindPaths(flow, simple object) error {
	var start, end object
	for _, raw := range list(flow["nodes"]) {
		n := obj(raw)
		switch n["type"] {
		case "START":
			start = obj(n["start"])
		case "END":
			end = obj(n["finish"])
		}
	}
	finish := obj(simple["finish"])
	inputs, outputs := list(start["artifacts"]), list(end["artifacts"])
	inputs, err := ActiveInputs(flow, inputs, obj(obj(simple["environment"])["variables"]), simple["value"])
	if err != nil {
		return err
	}
	if len(inputs) != len(list(simple["artifactInputs"])) || len(outputs) > 20 || len(inputs) > 20 ||
		!reflect.DeepEqual(outputs, list(finish["artifacts"])) || !empty(end["pathArtifactDefinitionIds"]) {
		return ErrUnsupported
	}
	seen := map[string]bool{}
	for _, raw := range list(finish["images"]) {
		var image taskworker.GraphImage
		data, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(data, &image) != nil || !image.Valid() || seen[image.ID] ||
			image.Source == "BUILT_IN" && c.Builds[image.BuildNodeID] == nil {
			return ErrUnsupported
		}
		c.Images = append(c.Images, image)
		seen[image.ID] = true
	}
	var paths []any
	images := 0
	for _, raw := range outputs {
		entry := obj(raw)
		if !seen[text(entry["artifactDefinitionId"])] {
			paths = append(paths, raw)
			continue
		}
		if !plainConfig(entry, "artifactDefinitionId", "buildNodeId", "pushRegistryId", "pushRepository") || images >= len(c.Images) ||
			c.Images[images].ID != entry["artifactDefinitionId"] || c.Images[images].BuildNodeID != text(entry["buildNodeId"]) {
			return ErrUnsupported
		}
		image := c.Images[images]
		if image.Push == nil {
			if entry["pushRegistryId"] != nil || entry["pushRepository"] != nil {
				return ErrUnsupported
			}
		} else {
			repo := image.Name
			if entry["pushRepository"] != nil {
				repo = text(entry["pushRepository"])
			}
			if image.Push.RegistryID != entry["pushRegistryId"] || image.Push.Repository != repo {
				return ErrUnsupported
			}
		}
		images++
	}
	if images != len(c.Images) || len(paths) != len(list(simple["pathArtifacts"])) || len(paths) != len(list(finish["pathArtifactDefinitionIds"])) {
		return ErrUnsupported
	}
	for i, raw := range list(simple["artifactInputs"]) {
		var input taskworker.GraphInput
		b, err := json.Marshal(raw)
		entry := obj(inputs[i])
		source := text(entry["source"])
		if entry["source"] == nil {
			source = "CURRENT"
		}
		if err != nil || json.Unmarshal(b, &input) != nil || input.Source != source || input.DefinitionID != entry["artifactDefinitionId"] {
			return ErrUnsupported
		}
		pending := simple["sourceValidationOnly"] == true && input.Source == "UPSTREAM" && input.ArtifactID == "" && input.SourceFlow != "" && input.Definition().ValidInput()
		if !pending && !input.Valid(c.Target) {
			return ErrUnsupported
		}
		if input.Kind == "DOCKER_IMAGE" && input.Source == "CURRENT" {
			var build string
			for _, d := range c.Images {
				if d.ID == input.DefinitionID {
					build = d.BuildNodeID
				}
			}
			if input.BuildNodeID != build {
				return ErrUnsupported
			}
		}
		c.Inputs = append(c.Inputs, input)
	}
	for i, raw := range list(simple["pathArtifacts"]) {
		var d taskworker.GraphPath
		b, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(b, &d) != nil || !d.Valid() || seen[d.ID] || !plainConfig(obj(paths[i]), "artifactDefinitionId") ||
			obj(paths[i])["artifactDefinitionId"] != d.ID || list(finish["pathArtifactDefinitionIds"])[i] != d.ID {
			return ErrUnsupported
		}
		seen[d.ID] = true
		c.Outputs = append(c.Outputs, d)
	}
	return nil
}

func (run *execution) captureResult(ctx context.Context, tx *sql.Tx, n *nodeRun, out object) (bool, error) {
	ids := []string{}
	for _, d := range run.route.commands.Outputs {
		var id string
		err := tx.QueryRowContext(ctx, `select id from artifacts where graph_run_id=$1 and graph_node_run_id=$2 and project_id=$3
		and artifact_definition_id=$4 and server_id=$5 and artifact_type='FILE' and artifact_kind=$6 and lifecycle_state='ACTIVE' and pruned_at is null`,
			run.id, n.id, run.project, d.ID, run.host.String, d.Kind).Scan(&id)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		ids = append(ids, id)
	}
	for _, d := range run.route.commands.Images {
		var id string
		err := tx.QueryRowContext(ctx, `select id from artifacts where graph_run_id=$1 and graph_node_run_id=$2 and project_id=$3
		and artifact_definition_id=$4 and server_id=$5 and artifact_type='DOCKER_IMAGE' and artifact_kind='DOCKER_IMAGE'
		and lifecycle_state='ACTIVE' and pruned_at is null and storage_key=$6`,
			run.id, n.id, run.project, d.ID, run.host.String, d.Reference(run.id)).Scan(&id)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		ids = append(ids, id)
	}
	out["artifactIds"] = ids
	return true, nil
}

func (c *commandSet) captures() bool { return len(c.Outputs)+len(c.Images) != 0 }
