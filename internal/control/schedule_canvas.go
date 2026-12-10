package control

import (
	"context"
	"errors"
	"fmt"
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
