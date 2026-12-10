package control

import (
	"github.com/google/uuid"
	"testing"
)

func checkMailRecovery(t *testing.T, q *request, project string) {
	t.Helper()
	var task, user string
	if e := q.row("select id from tasks where deleted_at is null limit 1").Scan(&task); e != nil {
		t.Fatal(e)
	}
	if e := q.row("select created_by from projects where id=?", project).Scan(&user); e != nil {
		t.Fatal(e)
	}
	insert := func(s string, args ...any) {
		t.Helper()
		if _, e := q.exec(s, args...); e != nil {
			t.Fatal(e)
		}
	}
	at := now()
	event, notice, mail := uuid.NewString(), uuid.NewString(), uuid.NewString()
	insert("insert into notification_events(id,task_id,project_id,stage,level,status,summary_json,created_at) values(?,?,?,'DEPLOY','FAILURE','FAILED','{}',?)", event, task, project, at)
	insert("insert into user_notifications(id,event_id,user_id,created_at) values(?,?,?,?)", notice, event, user, at)
	insert("insert into notification_mail(id,notification_id,status,available_at,attempts,lease_id,lease_expires_at) values(?,?,'SENDING',?,1,'lost-worker',?)", mail, notice, at, at-1)
	run := func() {
		t.Helper()
		if e := q.api.AdvanceNotificationMail(t.Context(), at); e != nil {
			t.Fatal(e)
		}
	}
	verify := func(want string, attempts int) {
		t.Helper()
		var got string
		var n int
		if e := q.row("select status,attempts from notification_mail where id=?", mail).Scan(&got, &n); e != nil || got != want || n != attempts {
			t.Fatal(got, n, e)
		}
	}
	run()
	run()
	verify("NEEDS_ATTENTION", 1)
	insert("update notification_mail set status='PENDING',available_at=0 where id=?", mail)
	run()
	verify("SKIPPED", 2)
	enabled := map[string]bool{"operation-schedules": true, "external-jobs": true, "notification-mail": true}
	if e := q.api.CheckBackgroundModules(t.Context(), enabled); e != nil {
		t.Fatal(e)
	}
	insert("alter table notification_mail rename to unavailable_mail_queue")
	if e := q.api.CheckBackgroundModules(t.Context(), enabled); e == nil {
		t.Fatal("reported ready with missing delivery queue")
	}
	insert("alter table unavailable_mail_queue rename to notification_mail")
}
