package control

import (
	"bytes"
	"errors"
	"mime"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/graphwebhook"
	"github.com/google/uuid"
)

var deliveryKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)
var deliveryCommit = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

func (q *request) eventInput(api bool) (string, object, error) {
	keys := []string{"inputValue", "repositoryId", "ref", "commitSha"}
	if api {
		keys = append(keys, "eventId")
	}
	b, err := q.body(keys...)
	if err != nil {
		return "", nil, err
	}
	key := q.Header.Get("X-Veyops-Delivery")
	if api {
		key = field(b, "eventId")
	}
	if !deliveryKey.MatchString(key) || b["inputValue"] != nil && !validTriggerText(b["inputValue"], 500) || b["repositoryId"] != nil && !catalogRunID.MatchString(field(b, "repositoryId")) || b["commitSha"] != nil && (!deliveryCommit.MatchString(field(b, "commitSha")) || strings.Trim(field(b, "commitSha"), "0") == "") {
		return "", nil, reject(400, "触发事件标识或参数无效")
	}
	if b["ref"] != nil {
		ref := field(b, "ref")
		if !strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/") || !validRef(ref) {
			return "", nil, reject(400, "Git 引用无效")
		}
	}
	delete(b, "eventId")
	if b["inputValue"] != nil {
		if redactLogText(field(b, "inputValue"), nil) != field(b, "inputValue") {
			return "", nil, reject(400, "不能将敏感信息作为条件参数")
		}
		b["value"] = b["inputValue"]
		delete(b, "inputValue")
	}
	if b["commitSha"] != nil {
		b["commitSha"] = strings.ToLower(field(b, "commitSha"))
	}
	return key, b, nil
}

func (q *request) invokeTrigger() (any, error) {
	id, err := resourceParam(q, "trigger")
	if err != nil {
		return nil, err
	}
	key, meta, err := q.eventInput(true)
	if err != nil {
		return nil, err
	}
	before, err := q.loadRule(id)
	if err != nil {
		return nil, err
	}
	if before.project != q.graphProject() || before.kind != "API" || !before.enabled {
		return nil, reject(404, "已启用的 API 规则不存在")
	}
	meta["invokedBy"], meta["eventSource"] = q.user.ID, "API"
	prepared, err := q.prepareRequestEvent(before, key, meta, false, providerDelivery{})
	if err != nil {
		return nil, err
	}
	var created []string
	out, err := q.write(operator, false, func(w *request) (any, error) {
		if err := w.lockRunProject(w.graphProject()); err != nil {
			return nil, err
		}
		r, err := w.loadRule(id)
		if err != nil {
			return nil, err
		}
		if r.project != w.graphProject() || r.kind != "API" || !r.enabled {
			return nil, reject(404, "已启用的 API 规则不存在")
		}
		if !sameTrigger(before, r) || w.user.ID != meta["invokedBy"] {
			return nil, reject(409, "规则或操作者已变更，请重新投递")
		}
		r.prepared = prepared
		event, runs, err := w.dispatchEvent(r, key, meta, false)
		created = runs
		return event, err
	})
	if err == nil {
		q.advanceBatch(created)
	}
	return out, err
}

func (q *request) authenticateHook(r *graphRule, lock bool) error {
	denied := reject(401, "Webhook 验证失败")
	if r.kind != "WEBHOOK" {
		return denied
	}
	for _, k := range []string{"Authorization", "X-Veyops-Delivery", "X-Veyops-Timestamp", "X-Veyops-Signature", "X-Gitea-Signature", "X-Gitea-Delivery", "X-Gitea-Event", "Content-Type", "Content-Encoding"} {
		if len(q.Header.Values(k)) > 1 {
			return denied
		}
	}
	secret, _, err := q.webhookKey(r.cfg, lock, false)
	if err != nil {
		return denied
	}
	h := graphwebhook.Headers{Protocol: field(r.cfg, "webhookProtocol"), Secret: secret, Authorization: q.Header.Get("Authorization"), Timestamp: q.Header.Get("X-Veyops-Timestamp"), EventID: q.Header.Get("X-Veyops-Delivery"), Signature: q.Header.Get("X-Veyops-Signature"), GiteaSignature: q.Header.Get("X-Gitea-Signature")}
	if !graphwebhook.Authenticate(h, bytes.NewReader(q.raw), time.Now()) {
		return denied
	}
	return nil
}

func (q *request) receiveGraphWebhook(test bool) (any, error) {
	media, _, err := mime.ParseMediaType(q.Header.Get("Content-Type"))
	encoding := q.Header.Get("Content-Encoding")
	if err != nil || media != "application/json" || encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, reject(415, "请发送未经压缩的 JSON 正文")
	}
	id, err := resourceParam(q, "trigger")
	if err != nil {
		return nil, err
	}
	// Unauthenticated senders cannot acquire a writer lease or project lock.
	before, err := q.loadRule(id)
	if err != nil || q.authenticateHook(before, false) != nil {
		return nil, reject(401, "Webhook 验证失败")
	}
	out, err := q.acceptGraphWebhook(before, test)
	// Translate after commit. A durable refusal and its audit must survive
	// a non-success response. Keep verification and other protocols intact.
	if !test && before.cfg["webhookProtocol"] == "GITEA" {
		return giteaReceipt(q.Header.Get("X-Gitea-Delivery"), obj(out), err), nil
	}
	return out, err
}

func (q *request) acceptGraphWebhook(before *graphRule, test bool) (any, error) {
	key, meta, provider, err := q.hookDelivery(field(before.cfg, "webhookProtocol"))
	if err != nil {
		return nil, err
	}
	liveGitea := !test && before.cfg["webhookProtocol"] == "GITEA"
	invalidPush := meta["ref"] == nil || meta["commitSha"] == nil && !provider.deleted || provider.clone == "" || provider.name == ""
	if liveGitea && (q.Header.Get("X-Gitea-Event") == "" || !provider.unsupported && invalidPush) {
		return nil, hookProblem("INVALID_DELIVERY")
	}
	if filtersPaths(before.cfg) && deliveryCommit.MatchString(provider.before) {
		meta["pushBase"] = strings.ToLower(provider.before)
	}
	meta["eventSource"] = before.cfg["webhookProtocol"]
	prepared, err := q.prepareRequestEvent(before, key, meta, test, provider)
	if err != nil {
		return nil, err
	}
	var created []string
	out, err := q.jobTransaction(func() (any, error) {
		if err := q.lockRunProject(before.project); err != nil {
			return nil, err
		}
		r, err := q.loadRule(before.id)
		if err != nil {
			return nil, err
		}
		if !sameTrigger(before, r) {
			return nil, hookProblem("RULE_CHANGED")
		}
		if err = q.authenticateHook(r, true); err != nil {
			return nil, err
		}
		if !r.enabled && !test {
			if liveGitea {
				return nil, hookProblem("RULE_PAUSED")
			}
			return nil, reject(404, "规则已暂停")
		}
		r.prepared = prepared
		event, runs, err := q.dispatchEvent(r, key, meta, test)
		created = runs
		return event, err
	})
	if err == nil && len(created) > 0 {
		if liveGitea && q.api.WakeWorker != nil {
			// A standalone runner scans committed QUEUED rows. The sender
			// need not wait for admission or node execution.
			q.api.WakeWorker()
		} else {
			q.advanceBatch(created)
		}
	}
	return out, err
}

func sameTrigger(a, b *graphRule) bool {
	return a.project == b.project && a.actor == b.actor && a.flow == b.flow && a.kind == b.kind && a.cfg["revision"] == b.cfg["revision"] && a.version == b.version && a.enabled == b.enabled
}

func (q *request) priorGraphEvent(r *graphRule, key, hash string) (object, error) {
	prior, err := q.rows(`select e.id,e.status,coalesce(e.run_id,c.run_id) as "runId",e.event_key as "eventId",e.request_hash,e.error,e.graph_version as version,c.id as "duplicateOf",e.input_value
   from execution_graph_trigger_events e`+canonicalTriggerJoin+`
   where e.trigger_id=? and e.event_key=?`, r.project, r.id, key)
	if err != nil || len(prior) == 0 {
		return nil, err
	}
	out := prior[0]
	if out["request_hash"] != hash {
		return nil, hookProblem("DELIVERY_CONFLICT")
	}
	delete(out, "request_hash")
	out["metadata"], err = parseObject(out["input_value"])
	delete(out, "input_value")
	return out, err
}

// A replay must not require a working SSH connection. Repeat the check
// under the project lock after probing in case another caller won the race.
func (q *request) prepareRequestEvent(r *graphRule, key string, meta object, test bool, provider providerDelivery) (*triggerPreparation, error) {
	hash := selectionHash([]any{key, test, meta})
	if r.cfg["webhookProtocol"] == "GITEA" {
		hash = selectionHash([]any{key, test, meta, provider.clone, provider.name, provider.unsupported})
	}
	if prior, err := q.priorGraphEvent(r, key, hash); err != nil {
		return nil, err
	} else if prior != nil {
		return &triggerPreparation{hash: hash}, nil
	}
	if !test && r.enabled && !approvedTrigger(r.cfg) {
		return nil, reject(409, triggerApprovalRequired)
	}
	p, err := q.prepareDelivery(r, meta, test, provider)
	if err != nil {
		return nil, err
	}
	p.hash = hash
	return p, nil
}

// Idempotency, event history, run creation and audit share the transaction
// holding the project lock. No remote execution is started until it commits.
func (q *request) dispatchEvent(r *graphRule, key string, meta object, test bool) (object, []string, error) {
	hash := selectionHash([]any{key, test, meta})
	if r.prepared != nil && r.prepared.hash != "" {
		hash = r.prepared.hash
	}
	if prior, err := q.priorGraphEvent(r, key, hash); err != nil || prior != nil {
		if prior != nil && !test && r.cfg["webhookProtocol"] == "GITEA" {
			prior["replayed"] = true
		}
		return prior, nil, err
	}
	actor, err := q.triggerOwner(r)
	if err != nil {
		var issue *problem
		if r.cfg["webhookProtocol"] == "GITEA" && !test && errors.As(err, &issue) {
			return nil, nil, hookProblem("NOT_AUTHORIZED")
		}
		return nil, nil, err
	}
	if r.kind != "API" {
		q.user = actor
	}
	event := uuid.NewString()
	status := "QUEUED"
	message, hookCode := "", ""
	var runs []string
	var parameters any
	var first any
	duplicate, skip, err := q.confirmObservation(r, meta)
	if err != nil {
		return nil, nil, err
	}
	if skip {
		return nil, nil, q.saveObservation(r, "", now())
	}
	switch {
	case r.prepared != nil && r.prepared.status != "":
		status, message, hookCode = r.prepared.status, r.prepared.reason, r.prepared.hookCode
	case duplicate != "":
		status, message = "IGNORED", "该分支变化已有触发事件"
		if err = q.row("select run_id from execution_graph_trigger_events where id=?", duplicate).Scan(&first); err != nil {
			return nil, nil, err
		}
	case !triggerMatches(r.cfg, meta):
		status = "IGNORED"
		message = "推送仓库或分支与规则不匹配"
	case test:
		status = "TESTED"
	case !r.enabled:
		status = "IGNORED"
		message = "触发规则已暂停"
	default:
		def, err := q.triggerDefinition(r.project, r.version, false)
		if err != nil {
			return nil, nil, err
		}
		in, plans, pin, err := q.triggerPlans(r, def, meta, true)
		// Reject the entire event before inserting its first member. Preserve
		// the durable REJECTED outcome used by other trigger policy failures.
		if err == nil {
			for _, plan := range plans {
				if err = q.checkProductionBoundary(in, plan); err != nil {
					break
				}
			}
		}
		if err == nil && r.cfg["planPin"] != pin {
			err = reject(409, "执行目标、凭据或运行配置已变化，请重新确认触发规则")
		}
		if err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return nil, nil, err
			}
			status, message, hookCode = "REJECTED", p.message, hookRejectionCode(p)
			break
		}
		if len(obj(in.inputs["parameters"])) > 0 {
			parameters = encode(in.inputs["parameters"])
		}
		in.submission = event
		for _, plan := range plans {
			run := uuid.NewString()
			if first == nil {
				first = run
			}
			in.key = "trigger-" + selectionHash([]string{event, plan.server})
			in.hash = selectionHash([]any{in.key, hash, plan.digest})
			trigger := selectFields(meta, "eventSource", "historicalPush", "verifiedHead", "sourceId", "repositoryId", "ref", "commitSha", "previousCommitSha", "checkoutNodeId", "upstreamRunId", "upstreamStatus", "upstreamVersion", "scheduledAt", "invokedBy")
			trigger["id"], trigger["eventId"], trigger["kind"], trigger["revision"] = r.id, event, r.kind, r.cfg["revision"]
			trigger["triggeredAt"] = firstValue(meta["scheduledAt"], now())
			plan.snapshot["trigger"] = trigger
			if err = q.insertControlRun(in, plan, run); err != nil {
				return nil, nil, err
			}
			runs = append(runs, run)
		}
	}
	if !test && r.cfg["webhookProtocol"] == "GITEA" && status == "REJECTED" {
		// Keep the public category independent from the private reason
		// and the request hash. Replays use the original decision.
		if hookCode == "" {
			hookCode = "POLICY_REJECTED"
		}
		meta["receiptCode"] = hookCode
	}
	stamp := now()
	_, err = q.exec(`insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,input_value,status,run_id,error,created_at,finished_at,graph_version,flow_id,rule_revision,duplicate_of,resolved_inputs)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, event, r.id, key, hash, encode(meta), status, first, optionalString(message), stamp, stamp, r.version, r.flow, r.cfg["revision"], optionalString(duplicate), parameters)
	if err != nil {
		return nil, nil, err
	}
	for _, run := range runs {
		if _, err = q.exec("insert into execution_graph_trigger_event_runs(event_id,run_id) values(?,?)", event, run); err != nil {
			return nil, nil, err
		}
	}
	if status != "REJECTED" {
		if err = q.saveObservation(r, event, stamp); err != nil {
			return nil, nil, err
		}
	}
	if err = q.audit("execution-graph.trigger.invoke", "execution-graph-trigger", r.id, object{"eventId": event, "status": status, "runCount": len(runs)}); err != nil {
		return nil, nil, err
	}
	return object{"id": event, "eventId": key, "duplicateOf": optionalString(duplicate), "metadata": meta, "status": status, "runId": first, "error": optionalString(message), "version": r.version}, runs, nil
}
