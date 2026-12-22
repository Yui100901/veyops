package control

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

// The HTTP preview and the confirming transaction use exactly the same
// ordered server set. A user may never turn a fixed batch into a subset.
func batchServerIDs(in graphStart, flow object) ([]string, error) {
	fixed := frozenServerIDs(flow, nil)
	selected := frozenServerIDs(nil, object{"inputs": in.inputs})
	if len(fixed) > 0 && in.inputs["serverIds"] != nil && !slices.Equal(selected, fixed) {
		return nil, reject(400, "本次运行需要使用执行流中配置的全部服务器")
	}
	ids := fixed
	if len(ids) == 0 {
		ids = selected
	}
	if len(ids) == 0 || len(ids) > 100 {
		msg := "请选择 1 至 100 台执行服务器"
		return nil, &problem{status: 400, message: msg, planIssue: object{"code": "BUILD_TARGET", "fieldId": "start.execution.serverId", "nodeId": in.flowID, "flowId": in.flowID, "message": msg}}
	}
	for i, id := range ids {
		if !buildFilterID(id) || i > 0 && ids[i-1] == id {
			return nil, reject(400, "执行服务器清单无效或包含重复项")
		}
	}
	return ids, nil
}

type nativeGraphBatch struct {
	in      graphStart
	source  *controlRunSource
	targets []object
	issues  []error
}

func (b *nativeGraphBatch) preview(q *request, i int) (object, error) {
	if err := b.issues[i]; err != nil {
		return nil, err
	}
	in := b.in
	if len(b.source.git) > 0 {
		var err error
		in.gitPins, err = q.resolveGraphGit(in, b.source.flow, []string{field(b.targets[i], "id")})
		if err != nil {
			return nil, err
		}
		if err = q.authorize(operator, false); err != nil {
			return nil, err
		}
	}
	plan, err := b.source.plan(in, b.targets[i], false)
	var facts needGraphFacts
	if errors.As(err, &facts) {
		in.factPins, err = q.resolveGraphFacts(in, facts)
		if err != nil {
			return nil, err
		}
		plan, err = b.source.plan(in, b.targets[i], false)
	}
	if err != nil {
		return nil, err
	}
	return plan.preview, nil
}

// Freeze all SSH identities in the same snapshot. A missing credential must
// be reported against its own member, without hiding other valid previews.
func (q *request) graphBatchInputs(in graphStart, pub *controlRunPlan, ids []string, commit bool) (*nativeGraphBatch, error) {
	src, err := q.controlSource(in, pub)
	if err != nil {
		return nil, err
	}
	if len(src.resources) > 0 && len(ids) > 1 && findObject(items(pub.flow["nodes"]), "type", "RESOURCE_ACTION") != nil {
		return nil, reject(409, "资源行为不支持重复展开至多台执行服务器")
	}
	// Trigger validation freezes definitions, not concrete upstream copies.
	// Manual previews, confirmations and retries share one check per input.
	if in.triggerType == "" {
		if err = q.graphArtifactInputs(in, src, ids); err != nil {
			return nil, err
		}
	}
	if commit {
		for _, id := range ids {
			if _, err = q.exec("update servers set id=id where id=?", id); err != nil {
				return nil, err
			}
		}
	}
	b := &nativeGraphBatch{in: in, source: src, targets: make([]object, len(ids)), issues: make([]error, len(ids))}
	targets, err := q.graphTargets(ids)
	if err == nil {
		for i, target := range targets {
			if b.targets[i], err = parseObject(encode(target)); err != nil {
				return nil, err
			}
		}
		return b, nil
	}
	var p *problem
	if !errors.As(err, &p) || p.status != 400 {
		return nil, err
	}
	for i, id := range ids {
		one, e := q.graphTargets([]string{id})
		if e != nil {
			if !errors.As(e, &p) || p.status != 400 {
				return nil, e
			}
			b.issues[i] = &problem{status: 400, message: p.message, planIssue: object{"code": "BUILD_TARGET", "fieldId": "start.execution.serverId", "nodeId": in.flowID, "flowId": in.flowID, "message": p.message}}
			continue
		}
		if b.targets[i], err = parseObject(encode(one[0])); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (q *request) prepareNativeBatch() (previewJob, error) {
	var j previewJob
	in, err := q.graphStartRequest(false, true, true)
	if err != nil {
		return j, err
	}
	_, err = q.graphGitTransaction(&in, false, func(snapshot *request) (any, error) {
		pub, err := snapshot.currentRunPublication(in, false)
		if err != nil {
			return nil, err
		}
		ids, err := batchServerIDs(in, pub.flow)
		if err != nil {
			return nil, err
		}
		batch, err := snapshot.graphBatchInputs(in, pub, ids, false)
		if err != nil {
			return nil, err
		}
		j = previewJob{q: q, ids: ids, native: batch, targetTimeout: 20 * time.Second, version: in.version}
		return nil, nil
	})
	return j, err
}

func (b *nativeGraphBatch) confirm(ids []string) ([]*controlRunPlan, error) {
	if len(b.source.git) > 0 && b.in.gitPins == nil {
		return nil, &needGraphGit{flow: b.source.flow, ids: ids}
	}
	plans := make([]*controlRunPlan, len(ids))
	hashes := make([][2]string, len(ids))
	needs := needGraphFacts{}
	var failures, changed []object
	var first *problem
	for i, id := range ids {
		err := b.issues[i]
		if err == nil {
			plans[i], err = b.source.plan(b.in, b.targets[i], true)
		}
		if err != nil {
			var facts needGraphFacts
			if errors.As(err, &facts) {
				maps.Copy(needs, facts)
				continue
			}
			var p *problem
			if !errors.As(err, &p) {
				return nil, err
			}
			if first == nil {
				first = p
			}
			failures = append(failures, object{"serverId": id, "message": p.message, "planIssue": p.planIssue})
			continue
		}
		hashes[i] = [2]string{id, plans[i].digest}
		if b.in.targetHashes != nil && b.in.targetHashes[id] != plans[i].digest {
			changed = append(changed, object{"serverId": id, "message": "此服务器的实际执行配置已变化，请重新预览"})
		}
	}
	if first != nil {
		return nil, &problem{status: first.status, message: first.message, planIssue: first.planIssue, details: object{"targetFailures": failures}}
	}
	if len(needs) > 0 {
		return nil, needs
	}
	if batchDigest(hashes) != b.in.expected || len(changed) > 0 || b.in.targetHashes != nil && len(b.in.targetHashes) != len(ids) {
		return nil, &problem{status: 409, message: "有服务器的实际执行配置已变化，请重新预览", details: object{"targetFailures": changed}}
	}
	return plans, nil
}

// A common first key prevents changes to the selection from escaping replay
// detection. The batch is durable even when the client loses the HTTP reply.
func (q *request) runGraphBatch() (any, error) {
	in, err := q.graphStartRequest(false, false, true)
	if err != nil {
		return nil, err
	}
	var created []string
	result, err := q.graphGitTransaction(&in, true, func(q *request) (any, error) {
		if err := q.lockRunProject(in.project); err != nil {
			return nil, err
		}
		pub, err := q.currentRunPublication(in, true)
		if err != nil {
			return nil, err
		}
		ids, err := batchServerIDs(in, pub.flow)
		if err != nil {
			return nil, err
		}
		selected := maps.Clone(in.inputs)
		selected["serverIds"] = ids
		hash := graphRunDigest([]any{"TARGET_BATCH", in.flowID, in.version, selected, in.expected})
		keys := make([]string, len(ids))
		for i, id := range ids {
			var member any
			if i > 0 {
				member = id
			}
			keys[i] = "targets-" + graphRunDigest([]any{in.key, member})
		}
		rows, err := q.rows(`select r.id,r.request_hash,r.idempotency_key,r.deleted_at,m.server_id,m.batch_id,m.attempt
    from execution_flow_runs r left join release_batch_members m on m.run_id=r.id
    where r.project_id=? and r.created_by=? and r.idempotency_key in (`+q.listParam()+") order by m.server_id", in.project, q.user.ID, encode(keys))
		if err != nil {
			return nil, err
		}
		runs := make([]object, len(ids))
		if len(rows) > 0 {
			if len(rows) != len(ids) {
				return nil, reject(409, "批量运行记录不完整或提交标识已被使用")
			}
			for i, row := range rows {
				if row["deleted_at"] != nil || row["request_hash"] != hash || row["idempotency_key"] != keys[i] || row["server_id"] != ids[i] || row["batch_id"] != rows[0]["id"] || row["attempt"] != int64(1) {
					return nil, reject(409, "此提交标识已用于另一组运行参数或批次已失效")
				}
				runs[i] = object{"runId": row["id"], "serverId": ids[i]}
			}
			return object{"batchId": rows[0]["id"], "runs": runs}, nil
		}
		pub, err = q.currentRunPublication(in, false)
		if err != nil {
			return nil, err
		}
		batch, err := q.graphBatchInputs(in, pub, ids, true)
		if err != nil {
			return nil, err
		}
		plans, err := batch.confirm(ids)
		if err != nil {
			return nil, err
		}
		in.submission = uuid.NewString()
		for i, server := range ids {
			run := uuid.NewString()
			in.key, in.hash = keys[i], hash
			if err = q.insertControlRun(in, plans[i], run); err != nil {
				return nil, err
			}
			created = append(created, run)
			if i == 0 {
				if _, err = q.exec(`insert into release_batches(id,project_id,inputs_json,created_at)
      select id,project_id,?,created_at from execution_flow_runs where id=?`, encode(in.inputs), run); err != nil {
					return nil, err
				}
			}
			if _, err = q.exec("insert into release_batch_members(batch_id,run_id,server_id,attempt) values(?,?,?,1)", created[0], run, server); err != nil {
				return nil, err
			}
			runs[i] = object{"runId": run, "serverId": server}
		}
		if err = q.audit("execution-flow.batch.create", "release-batch", created[0], object{"projectId": in.project, "flowId": in.flowID, "version": in.version, "servers": ids}); err != nil {
			return nil, err
		}
		return object{"runs": runs, "batchId": created[0]}, nil
	})
	if err == nil {
		q.advanceBatch(created)
	}
	return result, err
}

// Admission is strictly post-commit. A cancellation of the HTTP request
// leaves queued members for the runner's regular recovery scan.
func (q *request) advanceBatch(created []string) {
	r := q.api.graphRunner()
	for _, id := range created {
		if q.Context().Err() != nil {
			return
		}
		if err := r.Advance(q.Context(), id); err != nil && q.api.WakeWorker != nil {
			q.api.WakeWorker()
		}
	}
}
