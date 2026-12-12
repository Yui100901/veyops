package taskworker

import (
	"context"
	"encoding/json"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"testing"
)

func TestImageDownloadOwnershipAndReceipts(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, p := seedJob(t, q, 1)
		p.Steps[0].Command = ""
		put := func(operation, destination string) {
			raw, _ := json.Marshal(p)
			var data map[string]any
			_ = json.Unmarshal(raw, &data)
			data["imageOperation"] = map[string]string{"operation": operation, "destination": destination}
			raw, _ = json.Marshal(data)
			statement(t, q, "update tasks set task_type='IMAGE_OPERATION',payload_json=$1 where id=$2", string(raw), id)
		}
		if e := q.own(ctx); e != nil {
			t.Fatal(e)
		}
		put("EXPORT", "DOWNLOAD")
		if j, e := q.claim(ctx); e != nil || j != nil {
			t.Fatal(j, e)
		}
		q.ImageDownloads = true
		for _, pair := range [][2]string{{"EXPORT", "SERVER_DIRECTORY"}, {"MIGRATE", "DOWNLOAD"}, {"DELETE", ""}} {
			put(pair[0], pair[1])
			if j, e := q.claim(ctx); e != nil || j != nil {
				t.Fatal(j, e)
			}
		}
		put("EXPORT", "DOWNLOAD")
		j, e := q.claim(ctx)
		if e != nil || j == nil {
			t.Fatal(j, e)
		}
		h := NewHost(q, nil, t.TempDir(), 1)
		h.ImageDownload = func(c context.Context, j *Job, b Binding, guard func(context.Context) error) Result {
			if e := guard(c); e != nil {
				t.Fatal(e)
			}
			r := success()
			r.ImageArchive = &imagearchive.Evidence{Checksum: "checked"}
			return r
		}
		h.runJob(ctx, j)
		if s := status(t, q, id); s != "SUCCESS" {
			t.Fatal(s)
		}
		for _, name := range []string{"task_targets", "task_steps"} {
			var raw string
			if e := q.db.QueryRow(q.sql("select result_json from "+name+" where task_id=$1"), id).Scan(&raw); e != nil {
				t.Fatal(e)
			}
			var r struct{ ImageArchive imagearchive.Evidence }
			if e := json.Unmarshal([]byte(raw), &r); e != nil || r.ImageArchive.Checksum != "checked" {
				t.Fatal(raw, e)
			}
		}
	})
}

func TestImageTransferAdmissionsAndReceipts(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, p := seedJob(t, q, 2)
		p.Steps = p.Steps[:1]
		p.Steps[0].Command = ""
		raw, _ := json.Marshal(p)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		payload["imageOperation"] = map[string]any{"operation": "MIGRATE", "destinationServerIds": []string{p.Targets[1].ID}}
		raw, _ = json.Marshal(payload)
		statement(t, q, "update tasks set task_type='IMAGE_OPERATION',payload_json=$1 where id=$2", string(raw), id)
		q.ImageOperations = true
		if e := q.own(ctx); e != nil {
			t.Fatal(e)
		}
		j, e := q.claim(ctx)
		if e != nil || j == nil {
			t.Fatal(j, e)
		}
		h := NewHost(q, nil, t.TempDir(), 1)
		h.ImageDownload = func(context.Context, *Job, Binding, func(context.Context) error) Result {
			t.Fatal("transfer dispatched independently")
			return Result{}
		}
		h.ImageTransfer = func(ctx context.Context, j *Job, bs []Binding, fence func(context.Context) error, finish func(Binding, Result) error) error {
			var n int
			if e := q.db.QueryRowContext(ctx, q.sql("select count(*) from task_targets where task_id=$1 and status='RUNNING'"), j.ID).Scan(&n); e != nil || n != 2 {
				t.Fatal("partial reservation", n, e)
			}
			if e := fence(ctx); e != nil {
				return e
			}
			for _, b := range bs {
				r := success()
				r.ImageOperation = map[string]string{"digest": "verified"}
				if e := finish(b, r); e != nil {
					return e
				}
			}
			return nil
		}
		h.runJob(ctx, j)
		if got := status(t, q, id); got != "SUCCESS" {
			t.Fatal(got)
		}
		var n int
		if e := q.db.QueryRow(q.sql("select count(*) from task_targets where task_id=$1 and result_json like '%verified%'"), id).Scan(&n); e != nil || n != 2 {
			t.Fatal("target receipts", n, e)
		}
	})
}
