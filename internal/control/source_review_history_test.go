package control

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testSourceReviewHistory(t *testing.T, q *request, project, service, env string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	repo, modern, legacy := uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'review fixture','https://example.test/repo.git',0,0)", repo, project)
	sha := strings.Repeat("a", 40)
	put(`insert into repository_source_reviews(id,project_id,service_id,environment_id,repository_id,commit_sha,decision,reviewed_by,created_at,updated_at)
 select ?,id,?,?,?,?,'REVOKED',created_by,2,3 from projects where id=?`, modern, service, env, repo, sha, project)
	put(`insert into service_source_reviews(id,project_id,service_id,environment_id,commit_sha,decision,reviewed_by,created_at,updated_at)
 select ?,id,?,?,?,'APPROVED',created_by,1,4 from projects where id=?`, legacy, service, env, sha, project)
	path := "projects/" + project + "/services/" + service + "/environments/" + env + "/source-reviews"
	read := func(query string) []object {
		t.Helper()
		var out struct{ Data []object }
		if err := json.Unmarshal(call("GET", path+query, nil, 200).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	history := read("?commitSha=" + strings.ToUpper(sha))
	if len(history) != 2 || history[0]["id"] != legacy || history[0]["repositoryId"] != nil || history[1]["repositoryName"] != "review fixture" || history[1]["decision"] != "REVOKED" {
		t.Fatal(history)
	}
	if _, ok := history[0]["repositoryName"]; ok {
		t.Fatal(history[0])
	}
	if found := read("?repositoryId=" + repo); len(found) != 1 || found[0]["id"] != modern {
		t.Fatal(found)
	}
	if found := read("?commitSha=" + strings.Repeat("f", 64)); len(found) != 0 {
		t.Fatal(found)
	}
	call("GET", path+"?commitSha="+strings.Repeat("0", 40), nil, 400)
	call("GET", path+"?repositoryId=bad", nil, 400)
	call("GET", strings.Replace(path, project, uuid.NewString(), 1), nil, 404)
	put("delete from repository_source_reviews where id=?", modern)
	put("delete from service_source_reviews where id=?", legacy)
	put("delete from repositories where id=?", repo)
}
