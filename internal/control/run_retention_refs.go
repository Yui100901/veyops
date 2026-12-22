package control

import (
	"encoding/json"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
)

// The existing artifact collector and run history use the same approval and
// live deployment pins. Never reconstruct a version from a display name.
func (q *request) protectNativeDelivery(artifacts map[string]bool, byRun map[string]*historyRetentionGroup, stamp int64) error {
	runs := map[string]bool{}
	protect := func(id string) {
		if id == "" {
			return
		}
		runs[id] = true
		if g := byRun[id]; g != nil {
			g.Protected = "线上版本、发布或回滚基线"
		}
	}
	rows, err := q.rows("select key,value_json from system_settings where key like ? or key like ? order by key", runledger.TargetPrefix+"%", releaseRequestPrefix+"%")
	if err != nil {
		return err
	}
	for _, row := range rows {
		raw := []byte(field(row, "value_json"))
		if strings.HasPrefix(field(row, "key"), runledger.TargetPrefix) {
			var state runledger.State
			if err = json.Unmarshal(raw, &state); err != nil {
				return err
			}
			protect(state.Owner)
			protect(state.LastRun)
			protect(state.Applied)
			protect(state.Verified)
			continue
		}
		var approval approvalView
		if err = json.Unmarshal(raw, &approval); err != nil {
			return err
		}
		if g := byRun[approval.RunID]; g != nil {
			g.HistoryReason = "审批审计关联"
		}
		if (approval.Status == "PENDING" || approval.Status == "APPROVED") && (approval.ExpiresAt == 0 || stamp < approval.ExpiresAt) {
			for _, id := range approval.ArtifactIDs {
				artifacts[id] = true
			}
			if b := approval.Baseline; b != nil {
				protect(b.Applied)
				protect(b.Verified)
				protect(b.LastRun)
			}
		}
	}
	// Keep the immediately recoverable version. Following every predecessor
	// transitively would pin the entire deployment history.
	var current []string
	for id := range runs {
		current = append(current, runledger.ResultPrefix+id)
	}
	if len(current) > 0 {
		results, err := q.rows("select value_json from system_settings where key in ("+q.listParam()+")", encode(current))
		if err != nil {
			return err
		}
		for _, r := range results {
			var result runledger.Result
			if err = json.Unmarshal([]byte(field(r, "value_json")), &result); err != nil {
				return err
			}
			protect(result.PreviousVerified)
			protect(result.Restores)
		}
	}
	// Read only structural identifiers, not environment values or scripts.
	query := `select r.id,r.status,` + q.teamHistoryValue("simplified.artifactInputs") + ` as inputs,` +
		q.teamHistoryValue("simplified.workspaceSource.artifactId") + ` as workspace,` +
		q.teamHistoryValue("simplified.workspaceSource.runId") + ` as source,` + q.teamHistoryValue("trigger.upstreamRunId") + ` as upstream
 from execution_flow_runs r where r.deleted_at is null`
	if byRun == nil {
		active := []string{""}
		for id := range runs {
			active = append(active, id)
		}
		query += " and (r.id in (" + q.listParam() + ") or r.status in (" + activeRuns + ",'NEEDS_ATTENTION'))"
		rows, err = q.rows(query, encode(active))
	} else {
		rows, err = q.rows(query)
	}
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, status := field(row, "id"), field(row, "status")
		busy := runs[id] || status == "NEEDS_ATTENTION" || !terminalTask(status) && status != "SKIPPED"
		source := func(other string) {
			if g := byRun[other]; g != nil && g != byRun[id] {
				if busy {
					g.Protected = "排队、部署或在途运行引用"
				} else {
					g.HistoryReason = "其他运行的来源"
				}
			}
		}
		source(field(row, "source"))
		source(field(row, "upstream"))
		if busy {
			artifacts[field(row, "workspace")] = true
		}
		if raw := field(row, "inputs"); raw != "" {
			var inputs []struct{ ArtifactID, SourceRunID string }
			if err := json.Unmarshal([]byte(raw), &inputs); err != nil {
				return err
			}
			for _, input := range inputs {
				source(input.SourceRunID)
				if busy {
					artifacts[input.ArtifactID] = true
				}
			}
		}
	}
	delete(artifacts, "")
	return nil
}

func (q *request) retentionReferences(byRun map[string]*historyRetentionGroup, stamp int64) error {
	protected := map[string]bool{}
	if err := q.protectArchiveDeployments(protected); err != nil {
		return err
	}
	if err := q.protectNativeDelivery(protected, byRun, stamp); err != nil {
		return err
	}
	artifacts, err := q.rows("select id,logical_artifact_id,graph_run_id,temporary_root_id,pinned_at,pruned_at,archive_key,archive_deleted_at,lifecycle_state from artifacts where graph_run_id is not null or temporary_root_id is not null order by id")
	if err != nil {
		return err
	}
	for _, a := range artifacts {
		for _, key := range []string{"graph_run_id", "temporary_root_id"} {
			g := byRun[field(a, key)]
			if g == nil {
				continue
			}
			switch {
			case a["pinned_at"] != nil:
				g.Protected = "已固定产物"
			case protected[field(a, "id")] || protected[field(a, "logical_artifact_id")]:
				g.Protected = "产物仍被审批、发布或回滚引用"
			case a["pruned_at"] == nil || a["archive_key"] != nil && a["archive_deleted_at"] == nil:
				g.HistoryReason = "仍有产物或共享归档"
			}
		}
	}
	notices, err := q.rows("select s.value_json from operations_notices n join system_settings s on s.key=?||n.id where n.read_at is null", flowNoticeMembers)
	if err != nil {
		return err
	}
	for _, row := range notices {
		var members []flowNoticeMember
		if err = json.Unmarshal([]byte(field(row, "value_json")), &members); err != nil {
			return err
		}
		for _, member := range members {
			if g := byRun[member.ID]; g != nil {
				g.HistoryReason = "未读站内通知"
			}
		}
	}
	return nil
}
