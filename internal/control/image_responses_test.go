package control

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/moby/moby/client"
)

// The old digest is already present. A rejected pull must still fail, while a
// committed tag with a lost HTTP response can be confirmed by its immutable ID.
func TestImageMutationResponses(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "test.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	q := New(db, false).recoveryRequest(ctx)
	id := "sha256:" + strings.Repeat("a", 64)
	digest := "sha256:" + strings.Repeat("b", 64)
	ref := "example.test/changes@" + digest
	const target = "example.test/changes:copy"
	var tags, pulls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/v1.48")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case p == "/distribution/"+ref+"/json":
			fmt.Fprintf(w, `{"Descriptor":{"digest":%q}}`, digest)
		case p == "/images/"+ref+"/json", p == "/images/"+target+"/json" && tags.Load() > 0:
			fmt.Fprintf(w, `{"Id":%q,"RepoDigests":[%q]}`, id, ref)
		case p == "/images/"+target+"/json":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintln(w, `{"message":"tag not found"}`)
		case p == "/images/create" && r.Method == http.MethodPost:
			pulls.Add(1)
			fmt.Fprintln(w, `{"errorDetail":{"message":"registry rejected layer"}}`)
		case p == "/images/"+id+"/tag" && r.Method == http.MethodPost:
			tags.Add(1)
			panic(http.ErrAbortHandler)
		default:
			t.Errorf("unexpected Engine request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	c, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(fake.URL, "http://")), client.WithAPIVersion("1.48"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	run := func(operation string) (string, string, map[string]string) {
		t.Helper()
		evidence := map[string]string{}
		err := q.changeImage(ctx, c, imageAction{Operation: operation, Reference: ref, ImageID: id, NewReference: target}, "server", evidence, context.Context.Err)
		res := imageResult(err, evidence)
		return res.Status, res.Message, res.ImageOperation
	}
	deny := func(context.Context) error { return imageConflict("revoked") }
	if err := q.changeImage(ctx, c, imageAction{Operation: "TAG", Reference: ref, ImageID: id, NewReference: target}, "server", map[string]string{}, deny); err == nil || tags.Load() != 0 {
		t.Fatal("tag reached the daemon after authorization was revoked")
	}
	if status, message, _ := run("PULL"); status != "FAILED" || !strings.Contains(message, "进度流") || pulls.Load() != 1 {
		t.Fatal(status, message, pulls.Load())
	}
	if status, message, evidence := run("TAG"); status != "SUCCESS" || evidence["tag"] != target || evidence["imageId"] != id || tags.Load() != 1 {
		t.Fatal(status, message, evidence, tags.Load())
	}
}
