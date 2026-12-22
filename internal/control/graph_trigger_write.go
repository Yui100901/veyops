package control

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type graphRule struct {
	sceneID                                     string
	reviewGrants                                bool
	review                                      object
	probeBindings                               map[string]string
	prepared                                    *triggerPreparation
	id, project, graph, flow, name, kind, actor string
	cfg                                         object
	version, updated                            int64
	enabled                                     bool
	due                                         sql.NullInt64
}

func (q *request) loadRule(id string) (*graphRule, error) {
	r := &graphRule{id: id}
	var raw string
	var enabled int
	err := q.row(`select t.project_id,g.id,t.flow_id,t.name,t.kind,t.created_by,t.version,t.config_json,t.enabled,t.next_at,t.updated_at
 from execution_graph_triggers t join execution_graphs g on g.project_id=t.project_id
 join projects p on p.id=t.project_id where t.id=? and p.deleted_at is null and p.id<>?`, id, systemProject).Scan(&r.project, &r.graph, &r.flow, &r.name, &r.kind, &r.actor, &r.version, &raw, &enabled, &r.due, &r.updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "触发规则不存在")
	}
	if err != nil {
		return nil, err
	}
	r.enabled = enabled == 1
	if r.cfg, err = parseObject(raw); err != nil || r.cfg == nil {
		return nil, errors.New("invalid trigger config")
	}
	return r, nil
}

var triggerPrefix = regexp.MustCompile(`^refs/(heads|tags)/[a-zA-Z0-9_./-]{0,200}$`)

func validTriggerText(v any, n int) bool {
	s, ok := v.(string)
	return ok && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= n
}

func (q *request) triggerConfig(check bool, stamp int64) (*graphRule, []int64, error) {
	keys := []string{"name", "kind", "flowId", "version", "draftRevision", "enabled", "buildGrants", "expectedGrantHash", "inputValue", "cron", "timeZone", "credentialId", "upstreamFlowId", "upstreamStatus", "parameterMappings", "repositoryId", "sourceId", "cronMode", "buildOnFirstObservation", "webhookProtocol", "ref", "refPrefix", "tagPattern", "pushFilter"}
	if check {
		keys = append(keys, "triggerId")
	}
	b, err := q.body(keys...)
	if err != nil {
		return nil, nil, err
	}
	g, err := q.graphRow()
	if err != nil {
		return nil, nil, err
	}
	id := chi.URLParam(q.Request, "trigger")
	if check {
		id = field(b, "triggerId")
	}
	return q.configureGraphRule(b, g, nil, q.graphProject(), id, check, stamp)
}

// A proposed canvas is only used to validate a disabled rule before adoption.
// Actual writes always resolve the saved graph in the caller's transaction.
func (q *request) configureGraphRule(b, g, proposed object, project, id string, check bool, stamp int64) (*graphRule, []int64, error) {
	var err error
	r := &graphRule{project: project, graph: field(g, "id"), flow: field(b, "flowId"), name: strings.TrimSpace(field(b, "name")), kind: field(b, "kind"), id: id, actor: q.user.ID, updated: stamp}
	enabled, ok := b["enabled"].(bool)
	r.enabled = check || enabled
	if !ok || r.name == "" || !validTriggerText(b["name"], 100) || !flowPath.MatchString(r.flow) || !slices.Contains([]string{"API", "WEBHOOK", "CRON", "UPSTREAM"}, r.kind) {
		return r, nil, reject(400, "请检查触发规则名称、类型、开始节点和启用状态")
	}
	if r.id != "" && !catalogRunID.MatchString(r.id) {
		return r, nil, reject(400, "无效的触发器 ID")
	}
	var prior *graphRule
	if r.id != "" {
		prior, err = q.loadRule(r.id)
		if err != nil {
			return r, nil, err
		}
		if prior.project != r.project {
			return r, nil, reject(404, "该项目中没有此规则")
		}
	}
	r.version, _ = g["publishedVersion"].(int64)
	if b["version"] != nil && (!inRange(b["version"], 1, 2147483647, true) || b["version"] != float64(r.version)) {
		return r, nil, reject(409, "已发布版本已变化，请刷新后校验")
	}
	if b["draftRevision"] != nil && (!inRange(b["draftRevision"], 1, 2147483647, true) || b["draftRevision"] != float64(g["revision"].(int64))) {
		return r, nil, reject(409, "草稿已变更，请刷新后校验")
	}
	cfg := object{"revision": uuid.NewString(), "followLatest": true}
	r.cfg = cfg
	if b["pushFilter"] != nil {
		if r.kind != "WEBHOOK" {
			return r, nil, reject(400, "推送过滤仅支持 Gitea Webhook")
		}
		if err := validatePushFilter(b); err != nil {
			return r, nil, err
		}
		cfg["pushFilter"] = b["pushFilter"]
	}
	if b["tagPattern"] != nil {
		if r.kind != "WEBHOOK" || b["ref"] != nil || b["refPrefix"] != nil || !validTagPattern(field(b, "tagPattern")) {
			return r, nil, reject(400, "Git 标签仅用于源码 Webhook。请填写 *、名称前缀加 * 或 SEMVER，勿同时设置分支或引用前缀")
		}
		cfg["tagPattern"] = b["tagPattern"]
	}
	if r.enabled {
		if r.version < 1 {
			return r, nil, reject(400, "请先发布当前执行流")
		}
		cfg["enabledSince"] = stamp
	}
	if b["inputValue"] != nil {
		if !validTriggerText(b["inputValue"], 500) || redactLogText(field(b, "inputValue"), nil) != field(b, "inputValue") {
			return r, nil, reject(400, "触发条件值无效")
		}
		cfg["inputValue"] = field(b, "inputValue")
	}
	if b["parameterMappings"] != nil {
		m := obj(b["parameterMappings"])
		if m == nil || len(encode(m)) > 32768 || len(m) > 64 {
			return r, nil, reject(400, "触发参数映射无效或过大")
		}
		cfg["parameterMappings"] = m
	}
	var times []int64
	switch r.kind {
	case "CRON":
		zone := field(b, "timeZone")
		if zone == "" {
			zone = "Asia/Shanghai"
		}
		expr := strings.TrimSpace(field(b, "cron"))
		if !validTriggerText(expr, 160) || !validTriggerText(zone, 80) {
			return r, nil, reject(400, "请检查周期表达式和时区")
		}
		cal, err := schedule.Parse(expr, zone)
		if err != nil {
			return r, nil, reject(400, "请检查周期表达式和时区")
		}
		cursor := stamp
		for range 3 {
			cursor, err = cal.Next(cursor)
			if err != nil {
				return r, nil, reject(400, "无法生成有效的下次触发时间")
			}
			times = append(times, cursor)
		}
		cfg["cron"], cfg["timeZone"] = expr, zone
		mode := firstValue(b["cronMode"], "RUN")
		if mode != "POLL" && mode != "RUN" {
			return r, nil, reject(400, "定时触发模式无效")
		}
		cfg["cronMode"] = mode
		if mode == "POLL" {
			cfg["buildOnFirstObservation"] = b["buildOnFirstObservation"] == true
		}
		if r.enabled {
			r.due = sql.NullInt64{Int64: times[0], Valid: true}
		}
	case "UPSTREAM":
		upstream := field(b, "upstreamFlowId")
		status := firstValue(b["upstreamStatus"], "SUCCESS")
		if !flowPath.MatchString(upstream) || upstream == r.flow || status != "SUCCESS" && status != "FAILED" && status != "ANY" {
			return r, nil, reject(400, "请选择有效的上游执行流与完成状态")
		}
		cfg["upstreamFlowId"], cfg["upstreamStatus"] = upstream, status
	case "WEBHOOK":
		protocol := firstValue(b["webhookProtocol"], "SIGNED")
		if protocol != "SIGNED" && protocol != "BEARER" && protocol != "GITEA" {
			return r, nil, reject(400, "Webhook 验证方式无效")
		}
		cfg["webhookProtocol"] = protocol
		if prior != nil && prior.kind == "WEBHOOK" && (prior.cfg["generatedCredential"] == true || b["credentialId"] == prior.cfg["credentialId"] || !r.enabled && b["credentialId"] == nil) {
			for _, key := range []string{"credentialId", "credentialNonce", "generatedCredential"} {
				cfg[key] = prior.cfg[key]
			}
		}
		if b["credentialId"] != nil && b["credentialId"] != cfg["credentialId"] {
			if protocol != "SIGNED" || !catalogRunID.MatchString(field(b, "credentialId")) {
				return r, nil, reject(400, "请选择有效的签名凭据")
			}
			cfg["credentialId"], cfg["generatedCredential"] = b["credentialId"], false
			delete(cfg, "credentialNonce")
		}
		if field(cfg, "credentialId") != "" && r.enabled {
			_, nonce, err := q.webhookKey(cfg, !check, true)
			if err != nil {
				return r, nil, err
			}
			cfg["credentialNonce"] = nonce
		}
	}
	if r.kind == "API" || r.kind == "WEBHOOK" || cfg["cronMode"] == "POLL" {
		for _, key := range []string{"repositoryId", "sourceId", "ref", "refPrefix"} {
			if b[key] == nil {
				continue
			}
			v := field(b, key)
			if v == "" || key == "repositoryId" && !catalogRunID.MatchString(v) || key == "sourceId" && (!flowPath.MatchString(v) || len(v) > 64) || key == "ref" && (!strings.HasPrefix(v, "refs/heads/") || !validRef(strings.TrimPrefix(v, "refs/heads/"))) || key == "refPrefix" && !triggerPrefix.MatchString(v) {
				return r, nil, reject(400, "仓库或 Git 引用无效")
			}
			cfg[key] = v
		}
		if id := field(cfg, "repositoryId"); id != "" {
			var count int
			if err := q.row("select count(*) from repositories where id=? and project_id=? and archived_at is null", id, r.project).Scan(&count); err != nil {
				return r, nil, err
			}
			if count != 1 {
				return r, nil, reject(400, "仓库不属于当前项目或已归档")
			}
		}
	}
	if !r.enabled && (b["draftRevision"] != nil && b["version"] == nil || r.version == 0) {
		cfg["unpublished"] = true
		r.version = 0
	}
	def := proposed
	if def == nil {
		def, err = q.triggerDefinition(r.project, r.version, !r.enabled)
		if err != nil {
			return r, times, err
		}
	} else if r.id != "" || r.enabled || r.version != 0 {
		return r, times, reject(400, "预览仅支持未启用的新规则")
	}
	if _, err = triggerFlow(def, r.flow); err != nil {
		// A paused rule must remain pausable even after the old entry is removed.
		if !r.enabled && prior != nil && prior.flow == r.flow && prior.kind == r.kind {
			r.version = prior.version
			return r, times, nil
		}
		return r, times, err
	}
	if !r.enabled && len(obj(r.cfg["parameterMappings"])) > 0 {
		flow, _ := triggerFlow(def, r.flow)
		if _, err := triggerArtifactParameters(flow, obj(r.cfg["parameterMappings"])); err != nil {
			return r, times, err
		}
	}
	if !r.enabled && prior == nil {
		flow, _ := triggerFlow(def, r.flow)
		if sourceRule(r, flow) {
			scope, err := q.triggerCheckout(r, flow)
			if err != nil {
				return r, times, err
			}
			r.cfg["sourceId"] = scope.source
		}
	}
	if b["buildGrants"] != nil {
		if q.user.Role != "ADMIN" || proposed != nil || !r.enabled || r.version < 1 || b["version"] == nil || len(items(b["buildGrants"])) == 0 {
			return r, times, reject(400, "仅管理员可为已发布入口预检并启用构建凭据")
		}
		r.cfg["buildGrants"] = b["buildGrants"]
		r.cfg["followLatest"] = false
		r.reviewGrants = true
	}
	if r.enabled {
		if err := q.validateTriggerPlan(r, def); err != nil {
			return r, times, err
		}
		if r.reviewGrants && !check && (field(b, "expectedGrantHash") == "" || r.cfg["buildApproval"] != b["expectedGrantHash"]) {
			return r, times, reject(409, "请先预检并确认当前仓库、分支、凭据版本、消费步骤及目标")
		}
	}
	return r, times, nil
}

func (q *request) webhookKey(cfg object, lock, refresh bool) (string, string, error) {
	if q.api.Vault == nil {
		return "", "", reject(503, "凭据服务不可用")
	}
	var e secrets.Envelope
	sqlText := "select ciphertext,nonce,auth_tag from credentials where id=? and status='ACTIVE' and type='CUSTOM_SECRET'"
	if lock && q.api.Database.Dialect == "postgres" {
		sqlText += " for update"
	}
	err := q.row(sqlText, field(cfg, "credentialId")).Scan(&e.Ciphertext, &e.Nonce, &e.Tag)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !refresh && e.Nonce != cfg["credentialNonce"] {
		return "", "", reject(409, "Webhook 凭据已停用或变更，请重新确认规则")
	}
	if err != nil {
		return "", "", err
	}
	values, err := q.api.Vault.Open(e)
	if err != nil || values["value"] == "" {
		return "", "", reject(409, "Webhook 凭据内容不可用")
	}
	return values["value"], e.Nonce, nil
}

func (q *request) preflightTrigger() (any, error) {
	r, times, err := q.triggerConfig(true, now())
	if times == nil {
		times = []int64{}
	}
	out := object{"eligible": err == nil, "version": nil, "nextTimes": times}
	if r != nil {
		if r.version > 0 {
			out["version"] = r.version
		}
		if r.cfg["timeZone"] != nil {
			out["timeZone"] = r.cfg["timeZone"]
		}
	}
	if err == nil && r != nil && r.review != nil {
		out["grantReview"] = r.review
	}
	if err != nil {
		var p *problem
		if !errors.As(err, &p) || p.status >= 500 && p.status != 503 {
			return nil, err
		}
		issue := object{"message": p.message}
		if r != nil {
			issue["flowId"] = r.flow
		}
		if p.planIssue != nil {
			issue = p.planIssue
		}
		out["issue"] = issue
	}
	return out, nil
}

func (q *request) saveTrigger() (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	stamp := now()
	r, _, err := q.triggerConfig(false, stamp)
	if err != nil {
		return nil, err
	}
	return q.persistGraphRule(r, stamp, true)
}

// An AI draft receipt is durable. Never put a one-time webhook secret in it.
// Defer key creation until an administrator saves or enables the rule.
func (q *request) persistGraphRule(r *graphRule, stamp int64, issueKey bool) (object, error) {
	var err error
	out := object{"name": r.name, "kind": r.kind, "flowId": r.flow, "enabled": r.enabled, "nextAt": nil}
	if r.version > 0 {
		out["version"] = r.version
	}
	if r.due.Valid {
		out["nextAt"] = r.due.Int64
	}
	if issueKey && r.kind == "WEBHOOK" && field(r.cfg, "credentialId") == "" {
		if q.api.Vault == nil {
			return nil, reject(503, "凭据服务不可用")
		}
		var buf [32]byte
		rand.Read(buf[:])
		secret := base64.RawURLEncoding.EncodeToString(buf[:])
		e, err := q.api.Vault.Seal(map[string]string{"value": secret})
		if err != nil {
			return nil, err
		}
		id := uuid.NewString()
		if _, err = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,'CUSTOM_SECRET',?,?,?,?,?,?)", id, "Webhook · "+r.name, e.Ciphertext, e.Nonce, e.Tag, q.user.ID, stamp, stamp); err != nil {
			return nil, err
		}
		r.cfg["credentialId"], r.cfg["credentialNonce"], r.cfg["generatedCredential"] = id, e.Nonce, true
		out["secret"] = secret
	}
	op := "update"
	enabled := 0
	if r.enabled {
		enabled = 1
	}
	if r.id == "" {
		op = "create"
		r.id = uuid.NewString()
		_, err = q.exec(`insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,next_at,created_by,created_at,updated_at)
   values(?,?,?,?,?,?,?,?,?,?,?,?)`, r.id, r.project, r.flow, max(1, r.version), r.name, r.kind, encode(r.cfg), enabled, r.due, r.actor, stamp, stamp)
	} else {
		_, err = q.exec(`update execution_graph_triggers set flow_id=?,version=?,name=?,kind=?,config_json=?,enabled=?,next_at=?,created_by=?,updated_at=? where id=? and project_id=?`, r.flow, max(1, r.version), r.name, r.kind, encode(r.cfg), enabled, r.due, r.actor, stamp, r.id, r.project)
	}
	if err != nil {
		return nil, err
	}
	if err = q.audit("execution-graph.trigger."+op, "execution-graph-trigger", r.id, object{"projectId": r.project, "kind": r.kind, "enabled": r.enabled}); err != nil {
		return nil, err
	}
	if grants := items(r.cfg["buildGrants"]); len(grants) > 0 {
		if err = q.audit("credential.build.approve", "execution-graph-trigger", r.id, object{"projectId": r.project, "flowId": r.flow, "kind": r.kind, "grants": grants, "scope": r.review}); err != nil {
			return nil, err
		}
	}
	out["id"] = r.id
	if r.kind == "WEBHOOK" {
		out["receivePath"] = "/api/v1/graph-webhooks/" + r.id
	}
	for k, v := range r.cfg {
		if !slices.Contains([]string{"revision", "buildApproval", "credentialNonce", "enabledSince", "generatedCredential", "unpublished", "followLatest", "planPin"}, k) {
			out[k] = v
		}
	}
	return out, nil
}
