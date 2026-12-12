// Package agentreceipt journals tool invocations in the conversation that owns the turn.
package agentreceipt

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

type Call struct {
	Op, Actor, Role, Conversation, Run, CallID, Tool, Digest, Access, Mode, Resources, Token, Text string
	ChatLease                                                                                      string
	PolicyOrder                                                                                    []string
}

// The mixed-mode chat writer renews the same lease every 30 seconds.
const ChatLeaseDuration = 2 * time.Minute

func ChatKey(id string) string { return "ai:chat:" + id }

type result struct {
	State     string `json:"state"`
	Token     string `json:"token,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
	Text      string `json:"text,omitempty"`
	Proposal  string `json:"proposal,omitempty"`
}
type record struct {
	Run, CallID, Tool, Digest, Access, Holder, State string
	Kind, Mode, ResourcesHash, Proposal              string
}
type content struct {
	Access string `json:"accessKey"`
	Name   string `json:"name"`
	Text   string `json:"text"`
}

func identifiers(p Call) (string, string) {
	b, _ := json.Marshal([]string{p.Conversation, p.Run, p.CallID})
	id := uuid.NewSHA1(uuid.NameSpaceOID, b)
	return id.String(), uuid.NewSHA1(id, []byte("proposal")).String()
}

func Apply(ctx context.Context, db *store.Store, p Call) (result, error) {
	modelGrant := p.Op == "model-grant"
	if !modelGrant {
		if p.Op != "claim" && p.Op != "finish" || p.Tool == "" || len(p.Tool) > 256 || p.CallID == "" || len(p.CallID) > 512 || len(p.Text) > 250000 || p.Access == "" || uuid.Validate(p.Token) != nil {
			return result{}, errors.New("invalid tool receipt")
		}
		if sum, e := hex.DecodeString(p.Digest); e != nil || len(sum) != sha256.Size {
			return result{}, errors.New("invalid request digest")
		}
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return result{}, e
	}
	defer tx.Rollback()
	// Take the same lock as Go and Nest policy updates before locking a conversation.
	if _, e = tx.ExecContext(ctx, "insert into system_settings(key,value_json,updated_at) values($1,'{}',$2) on conflict(key) do update set updated_at=excluded.updated_at", "projects:dependency-graph-lock", time.Now().UnixMilli()); e != nil {
		return result{}, e
	}
	var mode, resources string
	var project sql.NullString
	var activeTurn bool
	// Serialize duplicate deliveries and session edits. Verify the persisted USER turn,
	// current owner and current account before reading a cached result.
	e = tx.QueryRowContext(ctx, `update ai_conversations set updated_at=updated_at where id=$1 and user_id=$2
 and exists(select 1 from users where id=$2 and role=$3 and status='ACTIVE' and must_change_password=0)
 and exists(select 1 from ai_messages where conversation_id=$1 and id=$4 and role='USER')
 returning permission_mode,resources_json,project_id,
 exists(select 1 from ai_messages where conversation_id=$1 and id=$4 and role='USER' and tool_call_json is null)`, p.Conversation, p.Actor, p.Role, p.Run).Scan(&mode, &resources, &project, &activeTurn)
	if errors.Is(e, sql.ErrNoRows) {
		return result{State: "denied"}, nil
	}
	if e != nil {
		return result{}, e
	}
	if mode != p.Mode || resources != p.Resources || modelGrant && !activeTurn {
		return result{State: "denied"}, nil
	}
	// A late model or tool callback must not write into a successor's turn.
	// Pre-lease writers are compatible only when there is no lease record.
	var holder string
	var updated int64
	e = tx.QueryRowContext(ctx, "select value_json,updated_at from system_settings where key=$1", ChatKey(p.Conversation)).Scan(&holder, &updated)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return result{}, e
	}
	if e == nil {
		var token string
		if p.ChatLease == "" || json.Unmarshal([]byte(holder), &token) != nil || token != p.ChatLease || updated <= time.Now().Add(-ChatLeaseDuration).UnixMilli() {
			return result{State: "denied"}, nil
		}
	} else if p.ChatLease != "" {
		return result{State: "denied"}, nil
	}
	allowed, e := currentGrants(ctx, tx, p, project.String)
	if e != nil {
		return result{}, e
	}
	if !allowed {
		return result{State: "denied"}, nil
	}
	if modelGrant {
		// The API keeps this grant on one child pipe and consumes it before opening HTTP.
		// A grant cannot confirm a proposal, enqueue a task or authorize another turn.
		return result{State: "authorized", Token: uuid.NewString(), ExpiresAt: time.Now().Add(15 * time.Second).UnixMilli()}, tx.Commit()
	}
	sum := sha256.Sum256([]byte(resources))
	resourcesHash := hex.EncodeToString(sum[:])
	callHash := sha256.Sum256([]byte(p.CallID))
	callID := hex.EncodeToString(callHash[:])
	id, proposal := identifiers(p)
	var raw, body string
	e = tx.QueryRowContext(ctx, "select tool_call_json,content_json from ai_messages where conversation_id=$1 and id=$2 and role='TOOL'", p.Conversation, id).Scan(&raw, &body)
	now := time.Now().UnixMilli()
	var meta record
	if errors.Is(e, sql.ErrNoRows) {
		if !activeTurn {
			return result{State: "denied"}, nil
		}
		if p.Op != "claim" {
			return result{State: "conflict"}, nil
		}
		meta = record{Run: p.Run, CallID: callID, Tool: p.Tool, Digest: p.Digest, Access: p.Access, Holder: p.Token, State: "running", Kind: "tool-receipt-v1", Mode: mode, ResourcesHash: resourcesHash, Proposal: proposal}
		encoded, _ := json.Marshal(meta)
		pending, _ := json.Marshal(content{p.Access, p.Tool, `{"status":"IN_PROGRESS"}`})
		_, e = tx.ExecContext(ctx, `insert into ai_messages (id,conversation_id,role,content_json,tool_call_json,created_at)
   select $1,$2,'TOOL',$3,$4,case when coalesce(max(created_at),0)>=$5 then max(created_at)+1 else $5 end from ai_messages where conversation_id=$2`, id, p.Conversation, string(pending), string(encoded), now)
		if e != nil {
			return result{}, e
		}
		_, e = tx.ExecContext(ctx, "update ai_conversations set updated_at=(select created_at from ai_messages where id=$1) where id=$2", id, p.Conversation)
		if e != nil {
			return result{}, e
		}
		return result{State: "claimed", Proposal: proposal}, tx.Commit()
	}
	if e != nil {
		return result{}, e
	}
	if e = json.Unmarshal([]byte(raw), &meta); e != nil {
		return result{}, e
	}
	if meta.Access != p.Access || meta.Mode != mode || meta.ResourcesHash != resourcesHash {
		return result{State: "denied"}, nil
	}
	if meta.Run != p.Run || meta.CallID != callID || meta.Digest != p.Digest || meta.Tool != p.Tool {
		return result{State: "conflict"}, nil
	}
	if p.Op == "finish" && meta.Holder != p.Token {
		return result{State: "conflict"}, nil
	}
	if meta.State == "done" {
		var saved content
		if e = json.Unmarshal([]byte(body), &saved); e != nil {
			return result{}, e
		}
		if p.Op == "finish" && saved.Text != p.Text {
			return result{State: "conflict"}, nil
		}
		return result{State: "done", Text: saved.Text}, nil
	}
	if meta.State != "running" {
		return result{}, errors.New("invalid tool receipt state")
	}
	if p.Op == "claim" {
		// A prior process may have committed the business write but lost its reply.
		// Return the durable business reference, never authorize another dispatch.
		var status string
		var task sql.NullString
		e = tx.QueryRowContext(ctx, "select status,task_id from ai_action_proposals where id=$1 and conversation_id=$2 and created_by=$3", proposal, p.Conversation, p.Actor).Scan(&status, &task)
		if errors.Is(e, sql.ErrNoRows) {
			return result{State: "running"}, nil
		}
		if e != nil {
			return result{}, e
		}
		value := map[string]string{"status": "RECONCILE", "proposalId": proposal, "proposalStatus": status}
		if task.Valid {
			value["taskId"] = task.String
		}
		b, _ := json.Marshal(value)
		return result{State: "running", Text: string(b)}, nil
	}
	if !json.Valid([]byte(p.Text)) {
		return result{}, errors.New("invalid tool response")
	}
	meta.State = "done"
	encoded, _ := json.Marshal(meta)
	receipt, _ := json.Marshal(content{p.Access, p.Tool, p.Text})
	_, e = tx.ExecContext(ctx, "update ai_messages set tool_call_json=$1,content_json=$2 where id=$3", string(encoded), string(receipt), id)
	if e != nil {
		return result{}, e
	}
	return result{State: "done", Text: p.Text}, tx.Commit()
}
