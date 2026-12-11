package control

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func checkPendingApprovals(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	id, host, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString()
	payload, _ := json.Marshal(object{"targets": []object{{"id": host, "credentialNonce": "private-fixture"}}, "pipeline": object{"commitSha": "abcd", "deploymentArtifacts": []object{{"id": artifact}}, "releasePolicy": object{"requireCodeReview": true}, "secretVariables": object{"secret": "private-fixture"}}})
	_, err := q.exec(`insert into tasks(id,name,task_type,status,payload_json,available_at,created_by,created_at,updated_at)
	values(?,'release','PIPELINE','PENDING',?,9007199254740991,?,1,1)`, id, string(payload), user)
	if err != nil {
		t.Fatal(err)
	}
	url := "deployments/approvals?taskId=" + id
	w := call("GET", url, nil, 200)
	var envelope struct {
		Data []struct {
			ID, CommitSHA          string
			ServerIDs, ArtifactIDs []string
			RequireCodeReview      bool
		}
	}
	if err = json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || len(envelope.Data) != 1 || strings.Contains(w.Body.String(), "private-fixture") {
		t.Fatal("unexpected approval projection", err)
	}
	r := envelope.Data[0]
	if r.ID != id || r.CommitSHA != "abcd" || len(r.ServerIDs) != 1 || r.ServerIDs[0] != host || len(r.ArtifactIDs) != 1 || r.ArtifactIDs[0] != artifact || !r.RequireCodeReview {
		t.Fatal("missing frozen approval scope")
	}
	call("GET", url+"&extra=1", nil, 400)
	call("GET", url+"&taskId="+id, nil, 400)
	call("GET", "deployments/approvals?commit=wrong", nil, 400)
	call("POST", "deployments/approvals/"+id+"/approve", object{}, 404)
	call("POST", "pipelines", object{}, 404)
	if _, err = q.exec("update tasks set available_at=1 where id=?", id); err != nil {
		t.Fatal(err)
	}
	w = call("GET", url, nil, 200)
	if strings.Contains(w.Body.String(), id) {
		t.Fatal("already released task still appears as pending")
	}
}
