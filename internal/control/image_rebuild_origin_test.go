package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestImageRebuildOrigins(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "origins.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("a", 64)
	put("insert into users(id,username,password_hash,created_at,updated_at) values('u','viewer','x',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	project, other, artifact, host := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	image := "sha256:" + strings.Repeat("1", 64)
	for _, id := range []string{project, other} {
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,?,?,'u',0,0)", id, id, id)
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'s','s',0,0)", id, id)
		put(`insert into artifacts(id,service_id,project_id,storage_key,storage_type,artifact_type,created_at,rebuilt_from_artifact_id,rebuilt_from_server_id,rebuilt_from_image_id)
			values(?,?,?,'result','REGISTRY_IMAGE','DOCKER_IMAGE',1,?,?,?)`, id, id, id, artifact, host, image)
	}
	recipe := `{"sources":[{"commitSha":"abc","repositoryId":"repo"}],"dockerfile":"container/Dockerfile","buildArgs":[{"name":"MODE","environmentSetId":"set","key":"MODE","revision":3,"value":"must-stay-private"}]}`
	put(`insert into artifacts(id,project_id,service_id,storage_type,artifact_type,storage_key,image_digest,image_build_recipe,created_at)
		values(?,?,?,'REGISTRY_IMAGE','DOCKER_IMAGE','web:test',?,?,0)`, artifact, project, project, image, recipe)
	router := chi.NewRouter()
	New(db, false).Register(router, map[string]bool{"docker-inventory": true}, "test")
	get := func(project, path string, code int) any {
		t.Helper()
		req := httptest.NewRequest("GET", prefix+"projects/"+project+"/image-rebuilds/"+path, nil)
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != code || strings.Contains(w.Body.String(), "must-stay-private") {
			t.Fatalf("%s: status %d or unexpected private field", path, w.Code)
		}
		var envelope struct{ Data any }
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	h := obj(get(project, "artifacts/"+artifact, 200))
	if field(h, "oldImageId") != "" || h["registryDigest"] != image || len(items(h["results"])) != 1 || obj(items(h["results"])[0])["id"] != project {
		t.Fatal(h)
	}
	pins := items(obj(h["recipe"])["buildArgs"])
	if len(pins) != 1 || obj(pins[0])["revision"] != float64(3) {
		t.Fatal(pins)
	}
	children := items(get(project, "servers/"+host+"/images/"+strings.Replace(image, ":", "%3A", 1), 200))
	if len(children) != 1 || obj(children[0])["id"] != project {
		t.Fatal(children)
	}
	get(other, "artifacts/"+artifact, 404)
	get(project, "servers/"+host+"/images/web", 400)
}
