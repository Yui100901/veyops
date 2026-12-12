package agentreceipt

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

func TestDurableToolReceipt(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { exerciseReceipt(t, "sqlite", filepath.Join(t.TempDir(), "agent.db")) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL")
		if dsn == "" {
			t.Skip("requires PostgreSQL")
		}
		db, err := store.Open(t.Context(), "postgres", dsn, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		schema := "agent_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err = db.Exec("create schema " + schema); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec("drop schema " + schema + " cascade"); err != nil {
				t.Error(err)
			}
		}()
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("options", "-c search_path="+schema)
		u.RawQuery = q.Encode()
		exerciseReceipt(t, "postgres", u.String())
	})
}

func exerciseReceipt(t *testing.T, driver, file string) {
	ctx := t.Context()
	open := func() *store.Store {
		db, e := store.Open(ctx, driver, file, false)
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
	original := Call{Op: "claim", Actor: "owner", Role: "OPERATOR", Conversation: "c", Run: "run", CallID: "call", Tool: "test", Digest: strings.Repeat("a", 64), Access: "f06ae7b23ccaf2203666c53c97b190757b9b1f3db4ed8b90a13249e07412ccc0", Mode: "CONFIRM", Resources: "[]", Token: uuid.NewString()}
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
	grant := original
	grant.Op = "model-grant"
	grant.Tool = ""
	leased := grant
	leased.ChatLease = uuid.NewString()
	check(leased, "denied")
	exec("insert into system_settings(key,value_json,updated_at) values($1,$2,$3)", ChatKey("c"), `"`+leased.ChatLease+`"`, time.Now().UnixMilli())
	check(leased, "authorized")
	check(grant, "denied")
	check(original, "denied")
	exec("update system_settings set updated_at=0 where key=$1", ChatKey("c"))
	check(leased, "denied")
	exec("update system_settings set value_json='\"replacement\"', updated_at=$1 where key=$2", time.Now().UnixMilli(), ChatKey("c"))
	check(leased, "denied")
	exec("delete from system_settings where key=$1", ChatKey("c"))
	first := check(grant, "authorized")
	second := check(grant, "authorized")
	if uuid.Validate(first.Token) != nil || first.Token == second.Token || first.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatal("invalid short-lived grant")
	}
	exec("update ai_messages set tool_call_json='{}' where id='run'")
	check(grant, "denied")
	past := original
	past.CallID = "new-on-completed-turn"
	check(past, "denied")
	check(original, "running")
	exec("update ai_messages set tool_call_json=null where id='run'")
	// The writer stopped after committing a proposal and before delivering the tool response.
	exec("insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,expires_at,created_at) values($1,'owner','c','test','{}','{}','LOW',$2,0)", owner.reply.Proposal, time.Now().Add(time.Hour).UnixMilli())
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
	// A stale, otherwise identical call must not expose the saved receipt or claim a new ID.
	exec("update ai_conversations set permission_mode='CONFIRM' where id='c'")
	exec("insert into ai_permission_policies(id,scope_key,scope_type,mode,scope_json,created_at,updated_at) values('s','system','SYSTEM','READ_ONLY','{}',0,0)")
	check(original, "denied")
	check(grant, "denied")
	freshID := original
	freshID.CallID = "later"
	check(freshID, "denied")
	pending := owner.call
	pending.Op = "finish"
	pending.Text = `{"safe":true}`
	check(pending, "denied")
	freshID.PolicyOrder = []string{"system"}
	check(freshID, "denied")
	freshID.Access = "bbf5accd9db5687262179a7b46f04713a7f810a06fce2e44b7d408c2dae7a373"
	freshID.Tool = "execute_command"
	check(freshID, "denied")
	freshID.Tool = "list_projects"
	check(freshID, "claimed")
	exec("update ai_permission_policies set scope_json=$1 where scope_key='system'", `{"deniedActions":["list_projects"]}`)
	check(freshID, "denied")
	freshID.Access = "3bf62327b8142d5c3edadc0ac966794b0b3fad0c14a354dfd2178583c3b53668"
	check(freshID, "denied")
	var count int
	if e := db.QueryRowContext(ctx, "select count(*) from ai_messages where role='TOOL'").Scan(&count); e != nil || count != 3 {
		t.Fatal(count, e)
	}
}
