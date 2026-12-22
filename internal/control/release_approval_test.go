package control

import (
	"maps"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestReleaseApprovalAPI(t *testing.T) {
	controlDatabases(t, testReleaseApprovalAPI)
}

func testReleaseApprovalAPI(t *testing.T, driver, location string) {
	f, env, scope := newScopedRunFixture(t, driver, location)
	type actor struct {
		id      string
		headers map[string]string
	}
	session := func(id string) actor {
		t.Helper()
		token := randomHex(32)
		f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)", uuid.NewString(), id, tokenHash(token), now()+600000)
		return actor{id, map[string]string{"Cookie": "veyops_session=" + token}}
	}
	account := func(name, role string) actor {
		t.Helper()
		id := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,?,'x',?,0,0)", id, name, role)
		return session(id)
	}
	applicant := actor{id: "u"}
	manager := account("manager", "ADMIN")
	reviewer := account("reviewer", "OPERATOR")
	other := account("other", "OPERATOR")
	// A designated reviewer only needs visibility, never permission to deploy.
	visibility := scope
	visibility.Revision, visibility.RunEnvironmentIDs = uuid.NewString(), nil
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+reviewer.id, encode(visibility))

	send := func(a actor, method, path string, b object, status int) object {
		t.Helper()
		return ruleResponse(t, f.call(t, method, path, b, a.headers), status)
	}
	const approvals = "access/approvals"
	protection := "access/environments/" + env.ID + "/protection"
	policy := object{"enabled": true, "revision": "", "environmentRevision": env.Revision, "approverIds": []string{manager.id, reviewer.id}}
	send(applicant, "PUT", protection, policy, 403)
	send(manager, "PUT", protection, object{"enabled": true, "revision": "", "environmentRevision": env.Revision, "approverIds": []string{}}, 400)
	saved := send(manager, "PUT", protection, policy, 200)
	send(manager, "PUT", protection, policy, 409)
	registered := findObject(items(send(manager, "GET", "access/protections", nil, 200)["items"]), "environmentId", env.ID)
	if field(saved, "revision") == "" || registered["revision"] != saved["revision"] || len(items(registered["approverIds"])) != 2 {
		t.Fatal("missing protection or approvers", registered)
	}

	const privateValue = "private-condition-value"
	requestBody := func(a actor) object {
		t.Helper()
		b := object{"environmentId": env.ID, "flowId": "start", "version": 1, "serverId": f.server, "inputs": object{"value": privateValue}}
		p := send(a, "POST", "access/preview", b, 200)
		if p["protected"] != true || field(p, "configurationHash") == "" {
			t.Fatal("preview did not require approval", p)
		}
		b["idempotencyKey"], b["expectedConfigurationHash"] = uuid.NewString(), p["configurationHash"]
		return b
	}
	// Even global administrators cannot submit a direct run, including a
	// different entry point targeting the same protected host.
	send(applicant, "POST", "access/run", requestBody(applicant), 403)
	send(manager, "POST", "access/run", requestBody(manager), 403)
	for _, flow := range []string{"start", "second"} {
		base := "projects/" + f.project + "/execution-graph/flows/" + flow + "/"
		plan := send(manager, "POST", base+"preview", object{"version": 1}, 201)
		send(manager, "POST", base+"run", object{"version": 1, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": plan["configurationHash"]}, 403)
		send(manager, "POST", base+"run-defaults", object{"version": 1, "idempotencyKey": uuid.NewString()}, 403)
	}

	entry := func(a actor, id string) object {
		t.Helper()
		list := send(a, "GET", approvals, nil, 200)
		for _, secret := range []string{privateValue, "ssh-token", "127.0.0.1", "sealedInput"} {
			if strings.Contains(encode(list), secret) {
				t.Fatal("approval list exposed private input or host details")
			}
		}
		return findObject(items(list["items"]), "id", id)
	}
	const reason = "Deploy build 123"
	submit := func(a actor, b object) string {
		t.Helper()
		b["reason"] = reason
		p := send(a, "POST", approvals, b, 201)
		if field(p, "id") == "" || p["status"] != "PENDING" {
			t.Fatal("missing pending request", p)
		}
		return field(p, "id")
	}
	action := func(a actor, id, verb string, b object, status int) {
		t.Helper()
		send(a, "POST", approvals+"/"+id+"/"+verb, b, status)
	}
	approve := object{"decision": "APPROVE", "comment": "checked"}
	// Administrator is on the approval list but owns this request.
	own := submit(manager, requestBody(manager))
	if p := entry(manager, own); p["canReview"] != false || p["canWithdraw"] != true {
		t.Fatal("unexpected self-service permissions", p)
	}
	action(manager, own, "decision", approve, 403)
	action(reviewer, own, "withdraw", object{}, 403)
	action(manager, own, "withdraw", object{}, 200)
	action(reviewer, own, "decision", approve, 409)
	action(manager, own, "execute", object{}, 409)
	if entry(manager, own)["status"] != "WITHDRAWN" {
		t.Fatal("withdrawal lost")
	}
	f.count(t, "audit_logs where action='release.withdraw' and user_id=?", 1, manager.id)

	rejected := submit(applicant, requestBody(applicant))
	action(reviewer, rejected, "decision", object{"decision": "REJECT", "comment": " "}, 400)
	action(reviewer, rejected, "decision", object{"decision": "REJECT", "comment": "missing change ticket"}, 200)
	action(applicant, rejected, "execute", object{}, 409)
	if entry(applicant, rejected)["status"] != "REJECTED" {
		t.Fatal("rejection lost")
	}
	f.count(t, "audit_logs where action='release.reject' and user_id=?", 1, reviewer.id)

	b := requestBody(applicant)
	send(applicant, "POST", approvals, b, 400)
	id := submit(applicant, b)
	if submit(applicant, b) != id {
		t.Fatal("submission replay created another approval")
	}
	f.count(t, "audit_logs where action='release.request' and user_id=?", 2, applicant.id)
	changed := maps.Clone(b)
	changed["reason"] = "Deploy build 999"
	send(applicant, "POST", approvals, changed, 409)
	changed = maps.Clone(b)
	changed["inputs"] = object{"value": "changed"}
	send(applicant, "POST", approvals, changed, 409)
	p := entry(reviewer, id)
	if p["requesterId"] != applicant.id || p["configurationHash"] != b["expectedConfigurationHash"] || p["reason"] != reason ||
		p["canReview"] != true || p["canExecute"] != false || entry(applicant, id)["canExecute"] != false {
		t.Fatal("invalid pending review", p)
	}
	action(applicant, id, "execute", object{}, 409)
	action(other, id, "decision", approve, 403)
	if entry(other, id) != nil {
		t.Fatal("unassigned operator can read release request")
	}
	// Policy membership alone does not grant visibility of the target.
	revoked := visibility
	revoked.ServerIDs = nil
	f.put(t, "update system_settings set value_json=? where key=?", encode(revoked), resourceUserPrefix+reviewer.id)
	action(reviewer, id, "decision", approve, 403)
	if entry(reviewer, id) != nil {
		t.Fatal("out-of-scope approver can read release request")
	}
	f.put(t, "update system_settings set value_json=? where key=?", encode(visibility), resourceUserPrefix+reviewer.id)
	f.count(t, "execution_flow_runs", 0)

	compete := func(a, b actor, path string, body object) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
		t.Helper()
		second := make(chan *httptest.ResponseRecorder, 1)
		go func() { second <- f.call(t, "POST", path, body, b.headers) }()
		return f.call(t, "POST", path, body, a.headers), <-second
	}
	first, second := compete(manager, reviewer, approvals+"/"+id+"/decision", approve)
	if first.Code == 409 {
		first, second = second, first
	}
	ruleResponse(t, first, 200)
	ruleResponse(t, second, 409)
	if p := entry(applicant, id); p["status"] != "APPROVED" || p["canExecute"] != true {
		t.Fatal("approval did not enable execution", p)
	}
	f.count(t, "audit_logs where action='release.approve'", 1)
	action(manager, id, "execute", object{}, 403)
	action(applicant, id, "execute", object{"inputs": object{"value": "changed"}}, 400)
	f.count(t, "execution_flow_runs", 0)
	// A failed execution audit must roll back both the newly inserted run
	// and the consumption of approval, leaving a safe retry.
	block := "create trigger stop_execute before insert on audit_logs when new.action='release.execute' begin select raise(abort,'fixture'); end"
	unblock := "drop trigger stop_execute"
	if driver == "postgres" {
		block = "alter table audit_logs add constraint stop_execute check (action<>'release.execute')"
		unblock = "alter table audit_logs drop constraint stop_execute"
	}
	f.put(t, block)
	action(applicant, id, "execute", object{}, 500)
	f.put(t, unblock)
	f.count(t, "execution_flow_runs", 0)
	if entry(applicant, id)["status"] != "APPROVED" {
		t.Fatal("failed audit consumed approval")
	}
	first, second = compete(applicant, applicant, approvals+"/"+id+"/execute", object{})
	run := ruleResponse(t, first, 201)
	replay := ruleResponse(t, second, 201)
	p = entry(applicant, id)
	if field(run, "runId") == "" || replay["runId"] != run["runId"] || p["runId"] != run["runId"] || p["status"] != "EXECUTED" || p["canExecute"] != false {
		t.Fatal("execution did not settle on one run", run, replay, p)
	}
	f.count(t, "audit_logs where action='release.execute' and user_id=?", 1, applicant.id)
	f.count(t, "execution_flow_runs where id=? and created_by=?", 1, run["runId"], applicant.id)

	// Revalidate the frozen request at execution, including the approving
	// account, approval lifetime, deployment plan and policy revision.
	approved := func() string {
		t.Helper()
		id := submit(applicant, requestBody(applicant))
		action(reviewer, id, "decision", approve, 200)
		return id
	}
	// Two different approvals of the same baseline can only create one
	// run. Reusing the old plan even after a rollback must stay impossible.
	a, bID := approved(), approved()
	var winner, loser string
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() { reply <- f.call(t, "POST", approvals+"/"+a+"/execute", object{}, applicant.headers) }()
	left := f.call(t, "POST", approvals+"/"+bID+"/execute", object{}, applicant.headers)
	right := <-reply
	winner, loser = bID, a
	if left.Code == 409 {
		left, right = right, left
		winner, loser = loser, winner
	}
	success := ruleResponse(t, left, 201)
	ruleResponse(t, right, 409)
	old := entry(applicant, loser)
	if old["status"] != "STALE" || old["canExecute"] != false || old["changedByRun"] != success["runId"] || field(old, "staleReason") == "" {
		t.Fatal("missing reason for approval invalidation", old)
	}
	f.count(t, "audit_logs where action='release.invalidate' and resource_id=?", 1, loser)
	f.count(t, "execution_flow_runs", 2)
	rollback := approved()
	if at(entry(applicant, rollback), "baseline", "revision") == at(entry(applicant, winner), "baseline", "revision") {
		t.Fatal("unchanged baseline after independent publication")
	}
	action(applicant, rollback, "execute", object{}, 201)
	action(applicant, loser, "execute", object{}, 409)
	f.count(t, "execution_flow_runs", 3)
	newPlan := approved()
	action(applicant, newPlan, "execute", object{}, 201)
	f.count(t, "execution_flow_runs", 4)
	disabled := approved()
	f.put(t, "update users set status='DISABLED' where id=?", reviewer.id)
	action(applicant, disabled, "execute", object{}, 409)
	if v := entry(applicant, disabled); v["status"] != "STALE" || v["canExecute"] != false {
		t.Fatal("disabled reviewer still appears valid")
	}
	f.put(t, "update users set status='ACTIVE' where id=?", reviewer.id)

	expired := approved()
	key := releaseRequestPrefix + expired
	var raw string
	if err := f.q.row("select value_json from system_settings where key=?", key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	record, err := parseObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, privateValue) || field(record, "sealedInput") == "" {
		t.Fatal("approved replay input must be encrypted")
	}
	record["expiresAt"] = now() - 1
	f.put(t, "update system_settings set value_json=? where key=?", encode(record), key)
	action(applicant, expired, "execute", object{}, 409)
	if entry(applicant, expired)["status"] != "EXPIRED" {
		t.Fatal("expired request still active")
	}
	stale := approved()
	f.put(t, "update credentials set nonce='rotated'")
	action(applicant, stale, "execute", object{}, 409)
	f.put(t, "update credentials set nonce='ssh-token'")

	changedVersion := approved()
	pending := submit(applicant, requestBody(applicant))
	f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,2,2,?,1,'u')", uuid.NewString(), f.project, encode(f.def))
	f.put(t, "update execution_graphs set published_version=2 where project_id=?", f.project)
	action(reviewer, pending, "decision", approve, 409)
	if entry(reviewer, pending)["status"] != "STALE" {
		t.Fatal("old publication still appears actionable")
	}
	action(applicant, changedVersion, "execute", object{}, 409)
	f.put(t, "update execution_graphs set published_version=1 where project_id=?", f.project)

	removed := approved()
	reduced := scope
	reduced.RunEnvironmentIDs = nil
	f.put(t, "update system_settings set value_json=? where key=?", encode(reduced), resourceUserPrefix+applicant.id)
	action(applicant, removed, "execute", object{}, 409)
	if entry(applicant, removed)["canExecute"] != false {
		t.Fatal("revoked environment still advertises execution")
	}
	f.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+applicant.id)
	revised := approved()
	scope.Revision = uuid.NewString()
	f.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+applicant.id)
	action(applicant, revised, "execute", object{}, 409)

	// Restoring a global grant removes the scope record. A fresh session
	// may preview the target again, but cannot revive the old approval.
	previous := submit(other, requestBody(other))
	action(reviewer, previous, "decision", approve, 200)
	scopePath := "users/" + other.id + "/access"
	limited := send(manager, "PUT", scopePath, object{"restricted": true, "revision": ""}, 200)
	send(manager, "PUT", scopePath, object{"restricted": false, "revision": limited["revision"]}, 200)
	send(other, "GET", approvals, nil, 401)
	restored := session(other.id)
	requestBody(restored)
	action(restored, previous, "execute", object{}, 409)

	updated := approved()
	policy["revision"] = saved["revision"]
	policy["approverIds"] = []string{manager.id}
	send(manager, "PUT", protection, policy, 200)
	action(applicant, updated, "execute", object{}, 409)
	if entry(applicant, updated)["status"] != "STALE" {
		t.Fatal("policy change did not invalidate request")
	}
	onlyReviewer := requestBody(manager)
	onlyReviewer["reason"] = reason
	send(manager, "POST", approvals, onlyReviewer, 409)
	// A named substitute cannot revive a request issued against an older
	// policy. A reviewer retains only their own decisions and only while
	// the project, entry, environment and physical host remain visible.
	readPolicy := func() object {
		return findObject(items(send(manager, "GET", "access/protections", nil, 200)["items"]), "environmentId", env.ID)
	}
	setApprovers := func(ids ...string) {
		policy["revision"] = readPolicy()["revision"]
		policy["approverIds"] = ids
		send(manager, "PUT", protection, policy, 200)
	}
	setApprovers(reviewer.id)
	waiting := submit(applicant, requestBody(applicant))
	withdraw := submit(applicant, requestBody(applicant))
	f.put(t, "update users set status='DISABLED' where id=?", reviewer.id)
	if blocked := entry(applicant, waiting); blocked["status"] != "BLOCKED" || blocked["blockedReason"] == nil || blocked["canWithdraw"] != true || blocked["canExecute"] != false {
		t.Fatal(blocked)
	}
	if targets := items(readPolicy()["blockedServerIds"]); len(targets) != 1 || targets[0] != f.server {
		t.Fatal(targets)
	}
	if preview := send(applicant, "POST", "access/preview", object{"environmentId": env.ID, "flowId": "start", "version": 1, "serverId": f.server}, 200); preview["approvalBlockedReason"] == nil {
		t.Fatal(preview)
	}
	noReviewer := requestBody(applicant)
	noReviewer["reason"] = reason
	send(applicant, "POST", approvals, noReviewer, 409)
	action(applicant, withdraw, "withdraw", object{}, 200)
	send(reviewer, "GET", approvals, nil, 401)
	f.put(t, "update users set status='ACTIVE' where id=?", reviewer.id)
	if item := entry(reviewer, waiting); item["status"] != "PENDING" || item["canReview"] != true {
		t.Fatal(item)
	}
	f.put(t, "update system_settings set value_json=? where key=?", encode(revoked), resourceUserPrefix+reviewer.id)
	if entry(applicant, waiting)["status"] != "BLOCKED" || entry(reviewer, rejected) != nil {
		t.Fatal("revoked access still usable")
	}
	f.put(t, "update system_settings set value_json=? where key=?", encode(visibility), resourceUserPrefix+reviewer.id)
	decided := approved()
	setApprovers(reviewer.id, other.id)
	for _, key := range []string{rejected, decided, updated} {
		item := entry(reviewer, key)
		if item["handledByMe"] != true || item["canReview"] != false || item["canExecute"] != false || item["canWithdraw"] != false {
			t.Fatal("lost handled decision or gained authority", item)
		}
		if entry(restored, key) != nil {
			t.Fatal("substitute saw earlier decision")
		}
	}
	if entry(applicant, waiting)["status"] != "STALE" || entry(applicant, decided)["status"] != "STALE" {
		t.Fatal("substitution revived pending or approved request")
	}
	action(reviewer, waiting, "decision", approve, 409)
	action(restored, waiting, "decision", approve, 409)
	action(applicant, decided, "execute", object{}, 409)
	setApprovers(other.id)
	if entry(reviewer, rejected)["handledByMe"] != true {
		t.Fatal("removed reviewer lost read-only history")
	}
	outside := visibility
	outside.ProjectIDs = []string{uuid.NewString()}
	f.put(t, "update system_settings set value_json=? where key=?", encode(outside), resourceUserPrefix+reviewer.id)
	if entry(reviewer, rejected) != nil || entry(manager, rejected) == nil {
		t.Fatal("project isolation or administrator audit broke")
	}
	f.put(t, "update system_settings set value_json=? where key=?", encode(visibility), resourceUserPrefix+reviewer.id)
	if entry(reviewer, rejected)["status"] != "REJECTED" {
		t.Fatal("history stayed hidden after restored visibility")
	}
	f.count(t, "execution_flow_runs", 4)
	f.count(t, "audit_logs where action='release.execute'", 4)
	f.count(t, "audit_logs where action like 'release.%' and details_json like ?", 0, "%"+privateValue+"%")
}
