package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/moby/moby/client"
	"golang.org/x/sync/singleflight"
)

// Session and resource permissions are checked for every caller. Only immutable,
// credential-versioned Engine observations are shared across concurrent requests.
type doctorGroup struct{ calls singleflight.Group }
type engineDoctor struct {
	At     int64               `json:"observedAt"`
	Engine string              `json:"engineId,omitempty"`
	Report *diagnostics.Report `json:"report,omitempty"`
	Error  string              `json:"error,omitempty"`
}

func collectDoctor(ctx context.Context, c *client.Client, location, engine string, logs bool) (engineDoctor, error) {
	start, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || start.Info.ID == "" || start.Info.ID != engine {
		return engineDoctor{}, fmt.Errorf("engine identity changed")
	}
	opts := diagnostics.Options{Location: location, RestartThreshold: 3, FailOn: "error", Thresholds: []string{"unhealthy=0", "restart_warnings=0"}}
	if logs {
		opts.LogKeywords = []string{"error", "failed", "fatal", "warn", "错误", "失败"}
		opts.LogTail = 20
		opts.MaxLogBytes = 64 << 10
		opts.MaxTotalLogBytes = 256 << 10
	}
	report, err := diagnostics.Collect(ctx, c, opts)
	if err != nil {
		return engineDoctor{}, err
	}
	end, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || end.Info.ID != engine {
		return engineDoctor{}, fmt.Errorf("engine identity changed")
	}
	return engineDoctor{At: now(), Engine: engine, Report: &report}, nil
}
func (q *request) hostDoctor(id, engine string, logs bool) engineDoctor {
	failed := engineDoctor{At: now(), Error: "主机未授权、不可达或引擎身份已变化"}
	ts, err := q.sshTargets([]string{id})
	if err != nil || len(ts) != 1 {
		return failed
	}
	t := ts[0]
	key := dockerEndpoint(t)
	result := q.api.doctors.calls.DoChan(fmt.Sprintf("%s/%s/%t", key, engine, logs), func() (any, error) {
		// One disconnected HTTP subscriber cannot cancel a sample used by another.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 20*time.Second)
		defer cancel()
		reader := q.api.recoveryRequest(ctx)
		var report engineDoctor
		e := reader.withDockerSocket(ctx, t, func(d dockerendpoint.Dial) error {
			c, e := dockerendpoint.Open(t.Socket, d)
			if e != nil {
				return e
			}
			defer c.Close()
			report, e = collectDoctor(ctx, c, t.ID, engine, logs)
			return e
		})
		return report, e
	})
	select {
	case <-q.Context().Done():
		return failed
	case v := <-result:
		if v.Err != nil {
			return failed
		}
		current, e := q.sshTargets([]string{id})
		if e != nil || len(current) != 1 || dockerEndpoint(current[0]) != key {
			return failed
		}
		return v.Val.(engineDoctor)
	}
}

// Keep the established platform evidence projections (IPAM, image layers,
// redacted excerpts, host samples and management-side Registry verification).
func (q *request) fleetDoctor() (any, error) {
	b, e := q.body("serverIds", "registryId", "imageId", "containerId", "logs")
	if e != nil {
		return nil, e
	}
	if q.api.SharedGraph == nil {
		return nil, reject(503, "平台证据服务不可用")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 3*time.Minute)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, q.api.SharedGraph.Origin.JoinPath(prefix, "docker-evidence").String(), bytes.NewBufferString(encode(b)))
	if e != nil {
		return nil, e
	}
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	req.Header.Set("Content-Type", "application/json")
	upstream := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := upstream.Do(req)
	if e != nil {
		return nil, reject(502, "平台证据服务不可达")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		if res.StatusCode >= 400 && res.StatusCode < 500 {
			return nil, reject(res.StatusCode, "诊断参数或权限无效")
		}
		return nil, reject(502, "平台证据服务不可用")
	}
	var envelope struct{ Data object }
	raw, e := io.ReadAll(io.LimitReader(res.Body, (32<<20)+1))
	if e != nil || len(raw) > 32<<20 || json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
		return nil, reject(502, "平台证据响应无效")
	}
	hosts := items(envelope.Data["servers"])
	if len(hosts) > 20 {
		return nil, reject(502, "主机数超过诊断预算")
	}
	logs, _ := b["logs"].(bool)
	var jobs sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, row := range hosts {
		host := obj(row)
		id := field(host, "serverId")
		engine := field(obj(host["report"]), "engineId")
		if engine == "" {
			host["doctor"] = engineDoctor{At: now(), Error: "没有可核验的 Docker 引擎身份"}
			continue
		}
		slots <- struct{}{}
		jobs.Go(func() { defer func() { <-slots }(); host["doctor"] = q.hostDoctor(id, engine, logs && i < 3) })
	}
	jobs.Wait()
	originalRole := q.user.Role
	if err := q.authorize(signed, false); err != nil {
		return nil, err
	}
	if q.user.Role != originalRole {
		return nil, reject(403, "角色已变化，请重新读取")
	}
	return envelope.Data, nil
}
