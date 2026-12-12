package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"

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
	if len(inputs) != len(list(simple["artifactInputs"])) || len(outputs) != len(list(simple["pathArtifacts"])) ||
		len(outputs) != len(list(finish["artifacts"])) || len(outputs) != len(list(finish["pathArtifactDefinitionIds"])) ||
		len(inputs) > 20 || len(outputs) > 20 || !empty(end["pathArtifactDefinitionIds"]) {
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
		if err != nil || json.Unmarshal(b, &input) != nil || !input.Valid(c.Target) || input.Source != source || input.DefinitionID != entry["artifactDefinitionId"] {
			return ErrUnsupported
		}
		c.Inputs = append(c.Inputs, input)
	}
	seen := map[string]bool{}
	for i, raw := range list(simple["pathArtifacts"]) {
		var d taskworker.GraphPath
		b, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(b, &d) != nil || !d.Valid() || seen[d.ID] || !plainConfig(obj(outputs[i]), "artifactDefinitionId") ||
			obj(outputs[i])["artifactDefinitionId"] != d.ID || obj(list(finish["artifacts"])[i])["artifactDefinitionId"] != d.ID || list(finish["pathArtifactDefinitionIds"])[i] != d.ID {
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
	out["artifactIds"] = ids
	return true, nil
}
