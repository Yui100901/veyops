package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func TestLiveImageRebuild(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	if socket == "" {
		t.Skip("requires disposable Docker Engine")
	}
	t.Setenv("DOCKER_HOST", "unix://"+socket)
	t.Setenv("DOCKER_CONTEXT", "default")
	f := newArtifactFixture(t, "sqlite", filepath.Join(t.TempDir(), "test.db"))
	router := chi.NewRouter()
	f.q.api.Register(router, map[string]bool{"image-rebuilds": true}, "test")
	f.router = router
	clone, sha, _ := rebuildRepository(t)
	repo, parent := uuid.NewString(), uuid.NewString()
	f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'rebuild',?,'main',0,0)", repo, f.project, clone)
	recipe := rebuildRecipe{Sources: []rebuildSource{{RepositoryID: repo, CommitSHA: sha, Path: "."}}, ContextPath: ".", Dockerfile: "Dockerfile"}
	f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,image_build_recipe,created_at)
 values(?,?,?,'DOCKER_IMAGE','DOCKER_IMAGE','LOCAL_IMAGE','example/old:history',?,1)`, parent, f.project, f.service, encode(recipe))
	path := "projects/" + f.project + "/image-rebuilds/"
	plan := f.post(t, path+"preview", object{"artifactId": parent}, 201)
	c, err := dockerendpoint.Open(socket, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = c.ImageRemove(context.Background(), field(plan, "reference"), client.ImageRemoveOptions{})
		c.Close()
	})
	startRebuildWorker(t, f)
	task := f.post(t, path+field(plan, "id")+"/execute", object{}, 201)
	waitRebuild(t, f, field(task, "taskId"), "SUCCESS")
	rows, err := f.q.rows("select * from artifacts where rebuilt_from_artifact_id=?", parent)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, len(rows))
	}
	r := rows[0]
	physical, err := parseObject(r["physical_json"])
	if err != nil || r["storage_key"] != plan["reference"] || r["source_commit"] != sha || r["archive_image_id"] != r["built_image_id"] || r["archive_key"] == nil {
		t.Fatal("missing rebuilt image identity", err)
	}
	if got := f.q.probeArtifactImage(sshTarget{}, physical, true, false); got != artifactAvailable {
		t.Fatalf("live image: %v", got)
	}
	if got := f.q.probeArtifactArchive(r); got != artifactAvailable {
		t.Fatalf("live archive: %v", got)
	}
}
