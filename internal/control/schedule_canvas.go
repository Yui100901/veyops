package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"time"
)

// The Go lease owns the clock. The graph engine still atomically compiles and
// links its flow runs using the same (revision, due) guard as manual approval.
func (a *API) dispatchCanvasSlot(parent context.Context, row object) error {
	if a.SharedGraph == nil || a.SharedGraph.Origin == nil || a.Vault == nil {
		return errors.New("画布调度执行器不可用")
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	id := field(row, "id")
	revision := fmt.Sprint(row["revision"])
	due := fmt.Sprint(row["next_run_at"])
	endpoint := a.SharedGraph.Origin.JoinPath(prefix, "operation-schedules", id, "canvas-slots", revision, due)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Veyops-Slot", a.Vault.ScheduleSlot(id+"/"+revision+"/"+due))
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("画布执行服务返回 HTTP %d", res.StatusCode)
	}
	return nil
}

// Compile the owner's graph outside the Go write transaction. First use can
// initialize the operation project in the graph service. The caller verifies
// the returned target hash and the pinned version under lock before saving.
func (q *request) compileCanvasSchedule(id string, input object) (object, error) {
	graph := q.api.SharedGraph
	if graph == nil || graph.Origin == nil {
		return nil, reject(503, "画布执行服务不可用")
	}
	payload := maps.Clone(input)
	for _, key := range []string{"anchorAt", "enabled", "expectedConfigurationHash"} {
		delete(payload, key)
	}
	url := graph.Origin.JoinPath(prefix, "operation-schedules", id, "preview")
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url.String(), bytes.NewBufferString(encode(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Veyops-Compile", "targets")
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, reject(503, "画布执行服务不可用")
	}
	defer res.Body.Close()
	var reply struct {
		Data  object
		Error struct{ Message string }
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&reply); err != nil {
		return nil, reject(502, "画布编译响应无效")
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return nil, reject(res.StatusCode, reply.Error.Message)
	}
	if res.StatusCode/100 != 2 || !targetDigest.MatchString(field(reply.Data, "targetHash")) || !targetDigest.MatchString(field(reply.Data, "configurationHash")) {
		return nil, reject(502, "画布编译结果无效")
	}
	return reply.Data, nil
}
