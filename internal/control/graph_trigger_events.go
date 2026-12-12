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
	if !deliveryKey.MatchString(key) || b["inputValue"] != nil && !validTriggerText(b["inputValue"], 500) || b["repositoryId"] != nil && !catalogRunID.MatchString(field(b, "repositoryId")) || b["commitSha"] != nil && !deliveryCommit.MatchString(field(b, "commitSha")) {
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
		meta["invokedBy"], meta["eventSource"] = w.user.ID, "API"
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
	if before.cfg["webhookProtocol"] != "SIGNED" {
		return nil, reject(409, "请先在执行流中完成仓库和分支绑定")
	}
	key, meta, err := q.eventInput(false)
	if err != nil {
		return nil, err
	}
	meta["eventSource"] = before.cfg["webhookProtocol"]
	var created []string
	out, err := q.jobTransaction(func() (any, error) {
		if err := q.lockRunProject(before.project); err != nil {
			return nil, err
		}
		r, err := q.loadRule(id)
		if err != nil {
			return nil, err
		}
		if r.project != before.project || r.cfg["revision"] != before.cfg["revision"] || r.version != before.version || r.enabled != before.enabled {
			return nil, reject(409, "规则已变更，请重新投递")
		}
		if err = q.authenticateHook(r, true); err != nil {
			return nil, err
		}
		if !r.enabled && !test {
			return nil, reject(404, "规则已暂停")
		}
		event, runs, err := q.dispatchEvent(r, key, meta, test)
		created = runs
		return event, err
	})
	if err == nil {
		q.advanceBatch(created)
	}
	return out, err
}

// Idempotency, event history, run creation and audit share the transaction
// holding the project lock. No remote execution is started until it commits.
func (q *request) dispatchEvent(r *graphRule, key string, meta object, test bool) (object, []string, error) {
	hash := selectionHash([]any{key, test, meta})
	prior, err := q.rows(`select id,status,run_id as "runId",event_key as "eventId",request_hash,error,graph_version as version from execution_graph_trigger_events where trigger_id=? and event_key=?`, r.id, key)
	if err != nil {
		return nil, nil, err
	}
	if len(prior) > 0 {
		out := prior[0]
		if out["request_hash"] != hash {
			return nil, nil, reject(409, "该事件标识已用于另一组触发参数")
		}
		delete(out, "request_hash")
		return out, nil, nil
	}
	actor, err := q.triggerOwner(r)
	if err != nil {
		return nil, nil, err
	}
	if r.kind != "API" {
		q.user = actor
	}
	event := uuid.NewString()
	status := "QUEUED"
	message := ""
	var runs []string
	var first any
	switch {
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
		if err == nil && r.cfg["planPin"] != pin {
			err = reject(409, "执行目标、凭据或运行配置已变化，请重新确认触发规则")
		}
		if err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return nil, nil, err
			}
			status, message = "REJECTED", p.message
			break
		}
		for _, plan := range plans {
			run := uuid.NewString()
			if first == nil {
				first = run
			}
			in.key = "trigger-" + selectionHash([]string{event, plan.server})
			in.hash = selectionHash([]any{in.key, hash, plan.digest})
			plan.snapshot["trigger"] = object{"id": r.id, "eventId": event, "kind": r.kind, "revision": r.cfg["revision"]}
			if err = q.insertControlRun(in, plan, run); err != nil {
				return nil, nil, err
			}
			runs = append(runs, run)
		}
	}
	stamp := now()
	_, err = q.exec(`insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,input_value,status,run_id,error,created_at,finished_at,graph_version,flow_id,rule_revision)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?)`, event, r.id, key, hash, encode(meta), status, first, optionalString(message), stamp, stamp, r.version, r.flow, r.cfg["revision"])
	if err != nil {
		return nil, nil, err
	}
	for _, run := range runs {
		if _, err = q.exec("insert into execution_graph_trigger_event_runs(event_id,run_id) values(?,?)", event, run); err != nil {
			return nil, nil, err
		}
	}
	if err = q.audit("execution-graph.trigger.invoke", "execution-graph-trigger", r.id, object{"eventId": event, "status": status, "runCount": len(runs)}); err != nil {
		return nil, nil, err
	}
	return object{"id": event, "eventId": key, "status": status, "runId": first, "error": optionalString(message), "version": r.version}, runs, nil
}
