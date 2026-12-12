package control

import (
	"context"
	"fmt"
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
