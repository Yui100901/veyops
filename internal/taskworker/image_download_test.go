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
