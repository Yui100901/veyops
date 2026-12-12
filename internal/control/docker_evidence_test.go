package control

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDockerEvidenceStandalone(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		id := "sha256:" + strings.Repeat("b", 64)
		layer := "sha256:" + strings.Repeat("a", 64)
		fixture := runtimeLogFixture{}
		fixture.engineAction = func(w http.ResponseWriter, r *http.Request, path string) bool {
			if r.Method != "GET" && r.Method != "HEAD" {
				t.Error("unexpected mutation", r.Method)
			}
			switch path {
			case "/_ping", "/info":
				return false
			case "/containers/json", "/networks":
				fmt.Fprint(w, "[]")
			case "/volumes":
				fmt.Fprint(w, `{"Volumes":[]}`)
			case "/images/json":
				fmt.Fprintf(w, `[{"Id":%q,"RepoTags":["demo:1"],"Size":7}]`, id)
			case "/images/" + id + "/json":
				fmt.Fprintf(w, `{"Id":%q,"RootFS":{"Layers":[%q]}}`, id, layer)
			case "/system/df":
				fmt.Fprintf(w, `{"Images":[{"Id":%q,"SharedSize":3}]}`, id)
			default:
				http.Error(w, "private-host", 403)
			}
			return true
		}
		_, router, server, token := setupRuntimeHTTP(t, driver, loc, &fixture)
		call := func(body object, want int) object {
			req := httptest.NewRequest("POST", prefix+"docker-evidence", strings.NewReader(encode(body)))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != want || strings.Contains(w.Body.String(), "private-host") {
				t.Fatal(w.Code, w.Body.String())
			}
			var data object
			if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			return obj(data["data"])
		}
		call(object{"serverIds": []string{server, server}}, 400)
		call(object{"serverIds": []string{server}, "logs": "true"}, 400)
		call(object{"serverIds": []string{server}, "imageId": "invalid"}, 400)
		data := call(object{"serverIds": []string{server, uuid.NewString()}, "imageId": id, "registryId": uuid.NewString()}, 201)
		rows := items(data["servers"])
		if len(rows) != 2 || at(rows[0], "report", "engineId") != "first" || at(rows[0], "layer", "complete") != true || at(rows[1], "status") != "UNAVAILABLE" || at(data, "registry", "success") != false {
			t.Fatal(data)
		}
		images := items(at(rows[0], "layer", "images"))
		if len(images) != 1 || at(images[0], "id") != id || encode(at(images[0], "layers")) != encode([]string{layer}) {
			t.Fatal(images)
		}
	})
}
func TestEvidenceNeighbors(t *testing.T) {
	rows := nearbyEvidence([]string{"not adjacent", "context", "Error", "警告", "失败", "tail", "not adjacent"})
	if len(rows) != 5 || rows[0]["line"] != 2 || rows[4]["line"] != 6 {
		t.Fatal(rows)
	}
}
