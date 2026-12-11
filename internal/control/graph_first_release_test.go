package control

import (
	"net/http/httptest"
	"testing"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

func testFirstGraphRelease(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	project := uuid.NewString()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'first release','first-release',?,0,0)", project, user)
	template, err := graphdraft.Template("COMPLETE_CI_CD", "DIRECTORY", "")
	if err != nil {
		t.Fatal(err)
	}
	def, err := graphdraft.Compile(obj(template["canvas"]), true)
	if err != nil {
		t.Fatal(err)
	}
	exec("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", project, project, encode(def))
	path := "projects/" + project + "/execution-graph"
	if data(call("GET", path, nil, 200))["firstReleaseAvailable"] != true {
		t.Fatal("template not eligible")
	}
	path += "/draft/first-release"
	call("POST", path, object{"expectedRevision": 1, "wholeWorkspace": true, "dockerfilePath": "Dockerfile"}, 400)
	call("POST", path, object{"expectedRevision": 1, "serviceId": uuid.NewString()}, 400)
	call("POST", path, object{"expectedRevision": 1, "buildCommand": "echo password=a-secret"}, 400)
	view := data(call("POST", path, object{"expectedRevision": 1, "wholeWorkspace": true, "buildCommand": "make build", "deployCommand": "make deploy", "serverIds": []string{}}, 201))
	if view["revision"] != float64(2) || view["firstReleaseAvailable"] != nil || len(items(at(view, "draft", "flows"))) != 3 {
		t.Fatal(view)
	}
	var count int
	if err = q.row("select count(*) from project_artifact_definitions where project_id=? and slug='workspace' and relative_path='.'", project).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	call("POST", path, object{"expectedRevision": 1}, 409)
	call("POST", path, object{"expectedRevision": 2}, 409)
}
