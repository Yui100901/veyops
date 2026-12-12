package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func testProviderRoutes(t *testing.T, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	const secret = "fixture-probe-value"
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(401)
			return
		}
		var b struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Model != "model-v2" || len(b.Messages) != 1 || b.Messages[0].Content != "Reply with OK only." {
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK fixture-probe-value"}}]}`))
	}))
	defer model.Close()
	create := data(call("POST", "ai/providers", object{"name": "probe", "model": "model-v1", "baseUrl": model.URL + "/v1/", "apiKey": secret, "enabled": true}, 201))
	id := field(create, "id")
	if id == "" || create["enabled"] != true || create["configured"] != true || create["baseUrl"] != model.URL+"/v1" {
		t.Fatal("provider did not activate")
	}
	path := "ai/providers/" + id
	update := data(call("PATCH", path, object{"model": "model-v2", "timeoutSeconds": 5}, 200))
	if update["model"] != "model-v2" || update["timeoutSeconds"] != float64(5) || update["credentialId"] != create["credentialId"] {
		t.Fatal("partial update lost a provider field")
	}
	call("PATCH", path, object{"credentialId": create["credentialId"], "apiKey": "other"}, 400)
	if strings.Contains(call("GET", "ai/providers", nil, 200).Body.String(), secret) {
		t.Fatal("provider response disclosed its key")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "false")
	call("POST", path+"/test", nil, 503)
	if entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY"); entry != "" {
		t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
		t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
		result := data(call("POST", path+"/test", nil, 201))
		if result["message"] != "OK [REDACTED]" || result["model"] != "model-v2" {
			t.Fatal("unexpected model probe result")
		}
	}
	call("DELETE", path, nil, 200)
	call("PATCH", path, object{}, 404)
}

func TestAgentProviderRevalidation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		provider := f.post(t, "providers", object{"name": "probe", "model": "model", "baseUrl": "https://example.invalid", "apiKey": "probe-fixture", "enabled": true}, 201)
		id := field(provider, "id")
		q := f.q
		q.token = f.token
		if err := q.authorize(admin, false); err != nil {
			t.Fatal(err)
		}
		b, err := q.providerProbeBinding(id)
		if err != nil || q.verifyProbeBinding(t.Context(), id, b) != nil {
			t.Fatal("provider not bound", err)
		}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		if q.verifyProbeBinding(t.Context(), id, b) == nil {
			t.Fatal("demoted actor could still probe")
		}
		f.put(t, "update users set role='ADMIN' where id='u'")
		f.put(t, "update credentials set nonce='changed' where id=?", b.credential.String)
		if q.verifyProbeBinding(t.Context(), id, b) == nil {
			t.Fatal("replaced key could still be used")
		}
	})
}
