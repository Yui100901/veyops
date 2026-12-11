package agentreceipt

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

func TestDurableToolReceipt(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "agent.db")
	open := func() *store.Store {
		db, e := store.Open(ctx, "sqlite", file, false)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	peer := open()
	if e := db.Migrate(ctx); e != nil {
		t.Fatal(e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("insert into users(id,username,password_hash,role,created_at,updated_at) values('owner','owner','x','OPERATOR',0,0),('other','other','x','OPERATOR',0,0)")
	exec("insert into ai_conversations(id,user_id,title,permission_mode,resources_json,created_at,updated_at) values('c','owner','test','CONFIRM','[]',0,0)")
	exec("insert into ai_messages(id,conversation_id,role,content_json,created_at) values('run','c','USER','{}',0),('another','c','USER','{}',1)")
	original := Call{Op: "claim", Actor: "owner", Role: "OPERATOR", Conversation: "c", Run: "run", CallID: "call", Tool: "test", Digest: strings.Repeat("a", 64), Access: "grant", Mode: "CONFIRM", Resources: "[]", Token: uuid.NewString()}
	type attempt struct {
		call  Call
		reply result
		err   error
	}
	ch := make(chan attempt, 2)
	for _, conn := range []*store.Store{db, peer} {
		p := original
		p.Token = uuid.NewString()
		go func() { r, e := Apply(ctx, conn, p); ch <- attempt{p, r, e} }()
	}
	var owner, duplicate attempt
	for range 2 {
		v := <-ch
		if v.err != nil {
			t.Fatal(v.err)
		}
		switch v.reply.State {
		case "claimed":
			owner = v
		case "running":
			duplicate = v
		default:
			t.Fatal(v.reply)
		}
	}
	if owner.reply.Proposal == "" || duplicate.call.Token == "" {
		t.Fatal("expected exactly one dispatcher")
	}
	check := func(p Call, want string) result {
		t.Helper()
		r, e := Apply(ctx, peer, p)
		if e != nil || r.State != want {
			t.Fatalf("got %+v, err %v, want %s", r, e, want)
		}
		return r
	}
	// The writer stopped after committing a proposal and before delivering the tool response.
	exec("insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,expires_at,created_at) values(?,'owner','c','test','{}','{}','LOW',?,0)", owner.reply.Proposal, time.Now().Add(time.Hour).UnixMilli())
	if v := check(original, "running"); !strings.Contains(v.Text, owner.reply.Proposal) {
		t.Fatal(v)
	}
	p := duplicate.call
	p.Op = "finish"
	p.Text = `{"safe":true}`
	check(p, "conflict")
	p = owner.call
	p.Op = "finish"
	p.Text = `{"safe":true}`
	check(p, "done")
	check(p, "done")
	if v := check(original, "done"); v.Text != p.Text {
		t.Fatal(v)
	}
	p.Text = `{"different":true}`
	check(p, "conflict")
	p = original
	p.Digest = strings.Repeat("b", 64)
	check(p, "conflict")
	p = original
	p.Access = "revoked"
	check(p, "denied")
	p = original
	p.Actor = "other"
	check(p, "denied")
	p = original
	p.Run = "another"
	check(p, "claimed")
	exec("update ai_conversations set permission_mode='READ_ONLY' where id='c'")
	check(original, "denied")
	p = original
	p.Mode = "READ_ONLY"
	check(p, "denied")
	var count int
	if e := db.QueryRowContext(ctx, "select count(*) from ai_messages where role='TOOL'").Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
}
