package control

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"

	"github.com/google/uuid"
)

type graphRetry struct {
	in       graphStart
	expected string
	created  string
}

func (q *request) previewGraphRetry() (any, error) {
	if _, err := q.body(); err != nil {
		return nil, err
	}
	retry := &graphRetry{}
	return q.graphGitTransaction(&retry.in, false, func(snapshot *request) (any, error) {
		return snapshot.prepareGraphRetry(retry)
	})
}

func (q *request) retryGraphMember() (any, error) {
	body, err := q.body("expectedConfigurationHash")
	if err != nil {
		return nil, err
	}
	expected := field(body, "expectedConfigurationHash")
	if !planHash.MatchString(expected) {
		return nil, reject(400, "请先预览重试目标")
	}
	retry := &graphRetry{expected: expected}
	result, err := q.graphGitTransaction(&retry.in, true, func(q *request) (any, error) {
		return q.prepareGraphRetry(retry)
	})
	if err == nil && retry.created != "" {
		q.advanceBatch([]string{retry.created})
	}
	return result, err
}

// The prior run is the idempotency boundary. Even two operators looking at
// the same failure cannot enqueue two replacements for the same attempt.
func (q *request) prepareGraphRetry(retry *graphRetry) (any, error) {
	expected := retry.expected
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	batch, err := resourceParam(q, "batch")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "run")
	if err != nil {
		return nil, err
	}
	if expected != "" {
		if err = q.lockRunProject(project); err != nil {
			return nil, err
		}
	}
	in := retry.in
	in.project = project
	var server, raw, original, status, trigger string
	var attempt int
	err = q.row(`select m.server_id,m.attempt,b.inputs_json,r.inputs_json,r.version,r.flow_id,r.status,coalesce(r.trigger_type,'MANUAL')
 from release_batch_members m join release_batches b on b.id=m.batch_id
 join execution_flow_runs r on r.id=m.run_id and r.project_id=b.project_id and r.execution_server_id=m.server_id
 join projects p on p.id=b.project_id and p.deleted_at is null
 where b.id=? and b.project_id=? and b.project_id<>? and r.id=? and r.deleted_at is null`, batch, project, systemProject, run).Scan(&server, &attempt, &raw, &original, &in.version, &in.flowID, &status, &trigger)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "原运行不在该批次中")
	}
	if err != nil {
		return nil, err
	}
	if trigger != "MANUAL" {
		return nil, controlRunUnavailable()
	}
	in.retryOf = run
	in.key = "retry-batch-" + run
	in.hash = graphRunDigest([]any{"TARGET_RETRY", batch, run, server, expected})
	var child, actor, hash string
	var removed sql.NullInt64
	err = q.row(`select m.run_id,r.created_by,r.request_hash,r.deleted_at from release_batch_members m
 join execution_flow_runs r on r.id=m.run_id where m.batch_id=? and m.server_id=? and m.previous_id=?`, batch, server, run).Scan(&child, &actor, &hash, &removed)
	if err == nil && expected != "" && actor == q.user.ID && hash == in.hash && !removed.Valid {
		return object{"batchId": batch, "runId": child}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil || status != "FAILED" && status != "PARTIAL_FAILED" {
		return nil, reject(409, "仅可重试该机最近一次已确认失败的运行")
	}
	var newer bool
	if err = q.row("select exists(select 1 from release_batch_members where batch_id=? and server_id=? and attempt>?)", batch, server, attempt).Scan(&newer); err != nil {
		return nil, err
	}
	if newer {
		return nil, reject(409, "此服务器已有更新的运行记录")
	}
	in.inputs, err = parseObject(raw)
	if err != nil || in.inputs == nil || validateGraphInputs(in.inputs) != nil {
		return nil, reject(409, "历史批次未保存完整的原始输入，请重新预览并创建新批次")
	}
	prior, err := parseObject(original)
	simple := obj(prior["simplified"])
	if err != nil || at(simple, "placement", "target", "id") != server || simple["release"] != nil || prior["automation"] != nil || prior["trigger"] != nil {
		return nil, reject(409, "原始来源无法完整核验，请重新预览并创建新批次")
	}
	pub, err := q.currentRunPublication(in, false)
	if err != nil {
		return nil, err
	}
	ids, err := batchServerIDs(in, pub.flow)
	if err != nil || !slices.Contains(ids, server) {
		return nil, reject(409, "此服务器不在原批次的目标范围中")
	}
	retry.in = in
	b, err := q.graphBatchInputs(in, pub, []string{server}, expected != "")
	if err != nil {
		return nil, err
	}
	if err = b.issues[0]; err != nil {
		return nil, err
	}
	plan, err := b.source.plan(in, b.targets[0], true)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(at(simple, "environment", "runtimeInputs"), at(plan.snapshot, "simplified", "environment", "runtimeInputs")) {
		return nil, reject(409, "运行参数值或来源已变化，请重新预览并创建新批次")
	}
	if !sameRetrySources(simple, obj(plan.snapshot["simplified"])) {
		return nil, reject(409, "源码或产物已变化，请重新预览并创建新批次")
	}
	if expected == "" {
		return object{"serverId": server, "configurationHash": plan.digest}, nil
	}
	if expected != plan.digest {
		return nil, reject(409, "该目标配置已变化，请重新预览")
	}
	var duplicate bool
	if err = q.row("select exists(select 1 from execution_flow_runs where project_id=? and created_by=? and idempotency_key=?)", project, q.user.ID, in.key).Scan(&duplicate); err != nil {
		return nil, err
	}
	if duplicate {
		return nil, reject(409, "批次重试记录已失效，请重新创建批次")
	}
	id := uuid.NewString()
	if err = q.insertControlRun(in, plan, id); err != nil {
		return nil, err
	}
	if _, err = q.exec("insert into release_batch_members(batch_id,run_id,server_id,attempt,previous_id) values(?,?,?,?,?)", batch, id, server, attempt+1, run); err != nil {
		return nil, err
	}
	if err = q.audit("execution-flow.batch.retry", "release-batch", batch, object{"runId": id, "serverId": server, "previousId": run, "attempt": attempt + 1}); err != nil {
		return nil, err
	}
	retry.created = id
	return object{"batchId": batch, "runId": id}, nil
}

// Retry is a new plan with fresh target, credential and configuration checks.
// Neither re-preview nor a freshly confirmed hash may switch the failed
// member to a different commit, workspace or input artifact.
func sameRetrySources(prior, current object) bool {
	workspace := func(plan object) any {
		if plan["workspaceSource"] == nil {
			return nil
		}
		return selectFields(obj(plan["workspaceSource"]), "kind", "artifactId", "runId", "fingerprint", "sources")
	}
	if !reflect.DeepEqual(workspace(prior), workspace(current)) {
		return false
	}
	for _, key := range []string{"sources", "artifactInputs"} {
		if prior[key] != nil && items(prior[key]) == nil {
			return false
		}
	}
	sameCheckout := func(a, b any) bool {
		return at(a, "id") == at(b, "id") &&
			at(a, "source", "repositoryId") == at(b, "source", "repositoryId") &&
			at(a, "source", "commitSha") == at(b, "source", "commitSha")
	}
	sameInput := func(a, b any) bool {
		for _, key := range []string{"key", "artifactDefinitionId", "kind", "source", "artifactId", "fingerprint"} {
			if at(a, key) != at(b, key) {
				return false
			}
		}
		return true
	}
	return slices.EqualFunc(items(prior["sources"]), items(current["sources"]), sameCheckout) &&
		slices.EqualFunc(items(prior["artifactInputs"]), items(current["artifactInputs"]), sameInput)
}
