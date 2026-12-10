package control

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func testRegistryRoutes(t *testing.T, q *request, router http.Handler, cookie *http.Cookie, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	config := `{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]}}`
	configID := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(config)))
	manifest := fmt.Sprintf(`{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},"layers":[]}`, configID, len(config))
	deny := false
	stale := false
	id := ""
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		if deny {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(200)
		case "/v2/_catalog":
			fmt.Fprint(w, `{"repositories":["org/app"]}`)
		case "/v2/org/app/tags/list":
			if stale {
				if _, e := q.exec("update registries set cache_revision=cache_revision+1 where id=?", id); e != nil {
					t.Error(e)
				}
			}
			fmt.Fprint(w, `{"tags":["latest"]}`)
		case "/v2/org/app/manifests/latest":
			fmt.Fprint(w, manifest)
		case "/v2/org/app/blobs/" + configID:
			fmt.Fprint(w, config)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fixture.Close()
	addr, _ := url.Parse(fixture.URL)
	q.api.RegistryTransport = fixture.Client().Transport
	defer func() { q.api.RegistryTransport = nil }()
	id = field(data(call("POST", "registries", object{"name": "private", "registryUrl": addr.Host}, 201)), "id")
	path := "images/registries/" + id
	call("POST", "registries/"+id+"/test", nil, 200)
	call("GET", path, nil, 200)
	call("GET", path+"/tags?repository=org%2Fapp", nil, 200)
	archive := func(platform string, status int) *httptest.ResponseRecorder {
		form := url.Values{"repository": {"org/app"}, "tag": {"latest"}, "platform": {platform}}
		r := httptest.NewRequest("POST", prefix+path+"/archive", strings.NewReader(form.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("archive: %d %s", w.Code, w.Body.String())
		}
		return w
	}
	w := archive("linux/amd64", 200)
	if w.Header().Get("X-Image-ID") != configID {
		t.Fatal("wrong config identity")
	}
	tr := tar.NewReader(bytes.NewReader(w.Body.Bytes()))
	entry, e := tr.Next()
	if e != nil || entry.Name != "manifest.json" {
		t.Fatal("incomplete archive", entry, e)
	}
	archive("linux/arm64", 502)
	stale = true
	call("GET", path+"/tags?repository=org%2Fapp", nil, 409)
	deny = true
	call("GET", path, nil, 502)
	call("PATCH", "registries/"+id, object{"registryUrl": "new.example"}, 200)
	var count int
	if e = q.row("select count(*) from registry_repositories where registry_id=?", id).Scan(&count); e != nil || count != 0 {
		t.Fatal("stale registry cache", count, e)
	}
	call("DELETE", "registries/"+id, nil, 200)
}
