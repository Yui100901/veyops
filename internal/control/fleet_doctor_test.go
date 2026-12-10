package control

import (
	"encoding/json"
	"fmt"
	"github.com/moby/moby/client"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetDoctorCLIContract(t *testing.T) {
	for _, status := range []string{"ok", "partial"} {
		t.Run(status, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" && r.Method != "HEAD" {
					t.Errorf("unexpected write %s", r.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
				case "/_ping":
					w.Header().Set("API-Version", "1.49")
					fmt.Fprint(w, "OK")
				case "/info":
					fmt.Fprint(w, `{"ID":"engine-a"}`)
				case "/version":
					fmt.Fprint(w, "{}")
				case "/containers/json":
					fmt.Fprint(w, `[{"Id":"web","Names":["/web"]}]`)
				case "/containers/web/json":
					fmt.Fprint(w, `{"Id":"web","State":{"Status":"running","Health":{"Status":"unhealthy","FailingStreak":4}},"Config":{"Env":["NOT_FOR_REPORT=private-value"]},"HostConfig":{},"RestartCount":5}`)
				case "/networks":
					if status == "partial" {
						http.Error(w, "private-value", 403)
						return
					}
					fmt.Fprint(w, "[]")
				case "/images/json":
					fmt.Fprint(w, "[]")
				case "/volumes":
					fmt.Fprint(w, `{"Volumes":[]}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			c, e := client.New(client.WithHost("tcp://"+strings.TrimPrefix(s.URL, "http://")), client.WithAPIVersion("1.49"))
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			r, e := collectDoctor(t.Context(), c, "east", "engine-a", false)
			if e != nil || r.Report.Status != status {
				t.Fatal(r, e)
			}
			if r.Report.Evaluation.Metrics["unhealthy"] != 1 || len(r.Report.Evaluation.Thresholds) != 2 {
				t.Fatal(r.Report)
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), "private-value") {
				t.Fatal("sensitive evidence exposed")
			}
			if _, e = collectDoctor(t.Context(), c, "east", "previous-engine", false); e == nil {
				t.Fatal("changed identity accepted")
			}
		})
	}
}
