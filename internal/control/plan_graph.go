package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"
)

// SharedPlanGraph is the migration boundary to the published project graph
// compiler and runner. Ordinary plan and task operations only use the Go store.
type SharedPlanGraph struct {
	Origin *url.URL
	Proxy  http.Handler
}
type graphInvocation struct{ body []byte }

func (q *request) compilePlan() (string, error) {
	graph := q.api.SharedGraph
	if graph == nil || graph.Origin == nil {
		return "", reject(503, "执行图编译服务不可用")
	}
	ctx, stop := context.WithTimeout(q.Context(), 15*time.Second)
	defer stop()
	endpoint := graph.Origin.JoinPath(prefix, "operation-plans", "_compile")
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint.String(), bytes.NewReader(q.raw))
	if e != nil {
		return "", e
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return "", reject(503, "执行图编译服务不可用")
	}
	defer res.Body.Close()
	var reply struct {
		Data struct {
			Entry string `json:"entryStartId"`
		}
		Error struct {
			Message string
			Details object
		}
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply); e != nil {
		return "", reject(502, "执行图编译服务响应无效")
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return "", &problem{status: res.StatusCode, message: reply.Error.Message, details: reply.Error.Details}
	}
	if res.StatusCode/100 != 2 || !planID.MatchString(reply.Data.Entry) {
		return "", reject(502, "无法编译执行图")
	}
	return reply.Data.Entry, nil
}
func (g graphInvocation) serve(w http.ResponseWriter, q *request) {
	req := q.Request.Clone(q.Context())
	req.Body = io.NopCloser(bytes.NewReader(g.body))
	req.ContentLength = int64(len(g.body))
	req.Header.Del("Content-Length")
	q.api.SharedGraph.Proxy.ServeHTTP(w, req)
}
