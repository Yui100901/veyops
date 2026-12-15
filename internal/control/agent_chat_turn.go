package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/agentreceipt"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

const (
	turnFailed      = `{"kind":"model-request-failed"}`
	turnComplete    = `{"kind":"model-request-complete"}`
	turnInterrupted = `{"kind":"model-request-interrupted"}`
)

var chatRequestID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}$")
var chatCommit = regexp.MustCompile("^(?:[a-f0-9]{40}|[a-f0-9]{64})$")

type chatInput struct {
	conversation, project, requestID, text string
	page                                   object
}

func (q *request) chatInput() (chatInput, error) {
	var in chatInput
	b, err := q.body("conversationId", "runId", "message", "context", "projectId")
	if err != nil {
		return in, err
	}
	in.text = strings.TrimSpace(field(b, "message"))
	if in.text == "" || !validText(field(b, "message"), 1, 16000) || strings.ContainsRune(in.text, 0) {
		return in, reject(400, "请输入有效消息，最多 16000 个字符")
	}
	for _, k := range []string{"conversationId", "projectId"} {
		if b[k] != nil && !agentPolicyID(field(b, k)) {
			return in, reject(400, "对话或项目标识无效")
		}
	}
	in.conversation = strings.ToLower(field(b, "conversationId"))
	in.project = strings.ToLower(field(b, "projectId"))
	in.requestID = field(b, "runId")
	if b["runId"] != nil && (!chatRequestID.MatchString(in.requestID) || in.conversation == "") {
		return in, reject(400, "指定运行标识时需要已有会话和有效的标识")
	}
	if b["context"] != nil {
		in.page, err = normalizeChatPage(obj(b["context"]))
	}
	return in, err
}

func normalizeChatPage(p object) (object, error) {
	fields := map[string][]string{
		"REPOSITORY": {"repositoryId", "commitSha", "serviceId"},
		"PIPELINE":   {"pipelineId"}, "TASK": {"taskId"}, "SERVICE": {"serviceId"},
		"OPERATION_PLAN": {"operationPlanId", "version"}, "COMMAND_TARGETS": {"serverIds"},
	}
	invalid := reject(400, "AI 页面上下文参数无效")
	kind := field(p, "kind")
	keys := fields[kind]
	if len(keys) == 0 || !known(p, append([]string{"kind"}, keys...)...) || kind != "OPERATION_PLAN" && p[keys[0]] == nil {
		return nil, invalid
	}
	page := object{"kind": kind}
	for _, k := range keys {
		if p[k] == nil {
			continue
		}
		switch k {
		case "serverIds":
			raw := items(p[k])
			if len(raw) == 0 || len(raw) > 100 {
				return nil, invalid
			}
			ids := []string{}
			for _, v := range raw {
				id, _ := v.(string)
				if !agentPolicyID(id) {
					return nil, invalid
				}
				ids = append(ids, strings.ToLower(id))
			}
			slices.Sort(ids)
			list := []any{}
			for _, id := range slices.Compact(ids) {
				list = append(list, id)
			}
			page[k] = list
		case "version":
			v, ok := p[k].(float64)
			if !ok || v < 1 || v > 9007199254740991 || v != float64(int64(v)) || p["operationPlanId"] == nil {
				return nil, invalid
			}
			page[k] = v
		case "commitSha":
			sha := strings.ToLower(field(p, k))
			if !chatCommit.MatchString(sha) {
				return nil, invalid
			}
			page[k] = sha
		default:
			if !agentPolicyID(field(p, k)) {
				return nil, invalid
			}
			page[k] = strings.ToLower(field(p, k))
		}
	}
	return page, nil
}

type chatConnection struct {
	ID, Endpoint, Model, Credential string
	Timeout                         int
	Envelope                        secrets.Envelope
}

func (q *request) chatConnection() (chatConnection, error) {
	var p chatConnection
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" || q.api.Vault == nil {
		return p, reject(503, "AI 助手已停用")
	}
	err := q.row(`select p.id,p.base_url,p.model,p.timeout_seconds,c.id,c.ciphertext,c.nonce,c.auth_tag
      from ai_providers p join credentials c on c.id=p.credential_id and c.type='API_KEY' and c.status='ACTIVE' where p.enabled=1`).Scan(&p.ID, &p.Endpoint, &p.Model, &p.Timeout, &p.Credential, &p.Envelope.Ciphertext, &p.Envelope.Nonce, &p.Envelope.Tag)
	if errors.Is(err, sql.ErrNoRows) {
		return p, reject(503, "请先配置并启用 AI Provider")
	}
	if err != nil {
		return p, err
	}
	endpoint, err := providerURL(p.Endpoint)
	if err != nil || p.Timeout < 5 || p.Timeout > 180 || p.Model == "" {
		return p, reject(400, "AI Provider 配置无效")
	}
	p.Endpoint = endpoint
	return p, nil
}

type chatTurn struct {
	scope                    agentreceipt.Call
	conn                     chatConnection
	key, project, mode, text string
	page                     object
	resources                []object
	history                  []object
	proposal                 object
	mixedTasks               bool
	analyzed                 map[string]agentRepository
	branchEvidence           map[string]map[string]agentRepository
	retriedOutputLimit       bool
	reviewedDraftIntent      bool
	replay                   bool
}

func (q *request) addChatMessage(id, conversation, role string, content object, meta any) error {
	var at int64
	if err := q.row("select coalesce(max(created_at),0) from ai_messages where conversation_id=?", conversation).Scan(&at); err != nil {
		return err
	}
	at = max(now(), at+1)
	if _, err := q.exec("insert into ai_messages(id,conversation_id,role,content_json,tool_call_json,created_at) values(?,?,?,?,?,?)", id, conversation, role, encode(content), meta, at); err != nil {
		return err
	}
	_, err := q.exec("update ai_conversations set updated_at=? where id=?", at, conversation)
	return err
}

func (q *request) startChat(in chatInput) (*chatTurn, error) {
	turn := &chatTurn{mixedTasks: q.api.MixedAgentTasks}
	_, err := q.write(signed, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		p, err := q.chatConnection()
		if err != nil {
			return nil, err
		}
		keys, err := q.api.Vault.Open(p.Envelope)
		if err != nil || keys["apiKey"] == "" {
			return nil, reject(400, "AI Provider 凭据不可用")
		}
		turn.conn, turn.key = p, keys["apiKey"]
		turn.text = redactModelText(in.text, turn.key)
		id := in.conversation
		if id == "" {
			project, err := q.conversationPageAccess(in.page, in.project)
			if err != nil {
				return nil, err
			}
			id = uuid.NewString()
			title := []rune(turn.text)
			at := now()
			if _, err = q.exec("insert into ai_conversations(id,user_id,title,project_id,permission_mode,resources_json,created_at,updated_at) values(?,?,?,?,'READ_ONLY','[]',?,?)", id, q.user.ID, string(title[:min(len(title), 80)]), nullText(project), at, at); err != nil {
				return nil, err
			}
			if in.page != nil {
				if err = q.addChatMessage(uuid.NewString(), id, "PAGE_CONTEXT", in.page, nil); err != nil {
					return nil, err
				}
			}
		}
		c, err := q.ownedConversation(id)
		if err != nil {
			return nil, err
		}
		if in.project != "" && in.project != c.project || in.page != nil && !reflect.DeepEqual(c.page, in.page) {
			return nil, reject(400, "运行时不能修改会话所属项目或页面上下文")
		}
		turn.page, turn.project = c.page, c.project
		access, err := q.historyGrants(c.page, c.project)
		if err != nil {
			return nil, err
		}
		var resources string
		if err = q.row("select resources_json from ai_conversations where id=? and user_id=?", id, q.user.ID).Scan(&resources); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(resources), &turn.resources); err != nil {
			return nil, err
		}
		for _, r := range turn.resources {
			if err = q.checkChatResource(c, r); err != nil {
				return nil, err
			}
		}
		views, err := q.conversations(id, c.project)
		if err != nil {
			return nil, err
		}
		if len(views) != 1 {
			return nil, reject(403, "会话权限已撤销")
		}
		turn.mode = field(views[0], "effectiveMode")
		run := uuid.NewString()
		if in.requestID != "" {
			run = "turn-" + selectionHash([]string{id, in.requestID})
		}
		turn.scope = agentreceipt.Call{Actor: q.user.ID, Role: q.user.Role, Conversation: id, Run: run, Access: access.key, Mode: c.mode, Resources: resources, PolicyOrder: access.policyOrder, ChatLease: uuid.NewString()}
		at := now()
		leaseKey := agentreceipt.ChatKey(id)
		var busy bool
		if err = q.row("select exists(select 1 from system_settings where key=? and updated_at>?)", leaseKey, at-agentreceipt.ChatLeaseDuration.Milliseconds()).Scan(&busy); err != nil {
			return nil, err
		}
		if !busy {
			// A process can exit after dispatch but before writing its final reply.
			// Keep its receipts and never automatically replay an orphaned turn.
			if _, err = q.exec("update ai_messages set tool_call_json=? where conversation_id=? and role='USER' and tool_call_json is null and id like 'turn-%'", turnInterrupted, id); err != nil {
				return nil, err
			}
		}
		var previous string
		var state sql.NullString
		err = q.row("select content_json,tool_call_json from ai_messages where id=? and conversation_id=? and role='USER'", run, id).Scan(&previous, &state)
		retry := err == nil
		if retry {
			prior, e := parseObject(previous)
			if e != nil {
				return nil, e
			}
			if field(prior, "text") != turn.text || field(prior, "requestId") != in.requestID {
				return nil, reject(409, "本轮请求标识已用于其他消息")
			}
			if state.String != turnFailed {
				turn.replay = true
				return nil, nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if busy {
			return nil, reject(409, "助手正在回复，请等待本轮结束")
		}
		if err = q.noPendingReview(id); err != nil {
			return nil, err
		}
		if _, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at", leaseKey, encode(turn.scope.ChatLease), at); err != nil {
			return nil, err
		}
		turn.history, err = q.chatHistory(id, c.mode, access)
		if err != nil {
			return nil, err
		}
		if retry {
			_, err = q.exec("update ai_messages set tool_call_json=null where id=? and conversation_id=?", run, id)
			return nil, err
		}
		content := object{"text": turn.text}
		if in.requestID != "" {
			content["requestId"] = in.requestID
		}
		return nil, q.addChatMessage(run, id, "USER", content, nil)
	})
	return turn, err
}

func (turn *chatTurn) check(q *request) error {
	changed := reject(409, "本轮授权、会话或模型配置已变化，请重新发送请求")
	s := turn.scope
	if q.user.ID != s.Actor || q.user.Role != s.Role {
		return changed
	}
	var active bool
	err := q.row(`select exists(select 1 from ai_conversations c join ai_messages m on m.conversation_id=c.id
       join system_settings l on l.key=? and l.value_json=? and l.updated_at>?
       where c.id=? and c.user_id=? and c.permission_mode=? and c.resources_json=?
       and m.id=? and m.role='USER' and m.tool_call_json is null)`, agentreceipt.ChatKey(s.Conversation), encode(s.ChatLease), now()-agentreceipt.ChatLeaseDuration.Milliseconds(), s.Conversation, s.Actor, s.Mode, s.Resources, s.Run).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return changed
	}
	a, err := q.historyGrants(turn.page, turn.project)
	if err != nil {
		return err
	}
	if a.key != s.Access {
		return changed
	}
	p, err := q.chatConnection()
	if err != nil {
		return err
	}
	if p != turn.conn {
		return changed
	}
	c, err := q.ownedConversation(s.Conversation)
	if err != nil {
		return err
	}
	if c.project != turn.project || !reflect.DeepEqual(c.page, turn.page) {
		return changed
	}
	for _, ref := range turn.resources {
		if err = q.checkChatResource(c, ref); err != nil {
			return err
		}
	}
	return nil
}

func (turn *chatTurn) read(q *request, f action) (any, error) {
	return signedSnapshot(func(r *request) (any, error) {
		if err := turn.check(r); err != nil {
			return nil, err
		}
		return f(r)
	})(q)
}

func (turn *chatTurn) renew(q *request) error {
	_, err := q.write(signed, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := turn.check(q); err != nil {
			return nil, err
		}
		_, err := q.exec("update system_settings set updated_at=? where key=? and value_json=?", now(), agentreceipt.ChatKey(turn.scope.Conversation), encode(turn.scope.ChatLease))
		return nil, err
	})
	return err
}

// Release the lease atomically with the terminal state. A late callback has
// no authority to finish a turn owned by another chat or successor process.
func (turn *chatTurn) close(q *request, state, answer string) error {
	s := turn.scope
	_, err := q.jobTransaction(func() (any, error) {
		if state == turnComplete {
			if err := q.authorize(signed, true); err != nil {
				return nil, err
			}
		}
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if state == turnComplete {
			if err := turn.check(q); err != nil {
				return nil, err
			}
			meta := encode(object{"Kind": "tool-turn-v1", "Run": s.Run, "Mode": s.Mode})
			if err := q.addChatMessage(uuid.NewString(), s.Conversation, "ASSISTANT", object{"text": answer, "accessKey": s.Access}, meta); err != nil {
				return nil, err
			}
		}
		lease, err := q.exec("delete from system_settings where key=? and value_json=?", agentreceipt.ChatKey(s.Conversation), encode(s.ChatLease))
		if err != nil {
			return nil, err
		}
		if n, err := lease.RowsAffected(); err != nil || n != 1 {
			return nil, reject(409, "本轮会话已结束")
		}
		res, err := q.exec("update ai_messages set tool_call_json=? where id=? and conversation_id=? and role='USER' and tool_call_json is null", state, s.Run, s.Conversation)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return nil, reject(409, "本轮消息已结束")
		}
		return nil, nil
	})
	return err
}
