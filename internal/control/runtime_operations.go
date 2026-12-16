package control

import (
	"context"
	"time"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/go-chi/chi/v5"
)

func (q *request) runtimeOperations() (any, error) {
	server, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	operation := chi.URLParam(q.Request, "operation")
	if operation != "" {
		operation, err = resourceParam(q, "operation")
		if err != nil {
			return nil, err
		}
	}
	if err := q.expireRuntimeOperations(server); err != nil {
		return nil, err
	}
	if operation == "" {
		if location := q.URL.Query().Get("locationId"); location != "" {
			return q.rows(runtimeOperationSelect+" where server_id=? and id in (select operation_id from runtime_change_links where location_id=?) order by created_at desc,id desc limit 20", server, location)
		}
		return q.rows(runtimeOperationSelect+" where server_id=? order by created_at desc,id desc limit 20", server)
	}
	return q.operationOnServer(server, operation)
}

const runtimeOperationSelect = `select id,server_id,actor_id,type,instance_id,name,action,status,
	observed,observed_at,created_at,engine_id from runtime_operations`

func runtimeOperationCutoff() int64 {
	return now() - (150 * time.Second).Milliseconds()
}

func (q *request) expireRuntimeOperations(server string) error {
	// The remote command may have run before its worker stopped. Expire the
	// claim without dispatching another command or changing its observation.
	_, err := q.exec("update runtime_operations set status='UNCERTAIN' where server_id=? and status='PROCESSING' and created_at<?",
		server, runtimeOperationCutoff())
	return err
}

func (q *request) operationOnServer(server, operation string) (object, error) {
	rows, err := q.rows(runtimeOperationSelect+" where server_id=? and id=?", server, operation)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "找不到该服务操作")
	}
	return rows[0], nil
}

func (q *request) observeRuntimeOperation(row object, target sshTarget) string {
	var items []dockerinventory.Instance
	var err error
	switch row["type"] {
	case "SYSTEMD":
		items, err = q.systemdUnits(target)
	case "DOCKER":
		engine := field(row, "engine_id")
		if engine == "" {
			return "UNAVAILABLE"
		}
		err = q.readDocker(target, func(ctx context.Context, reader *dockerReader) error {
			var readErr error
			items, readErr = reader.BoundContainers(ctx, engine)
			return readErr
		})
	default:
		return "UNAVAILABLE"
	}
	if err != nil {
		return "UNAVAILABLE"
	}
	for _, item := range items {
		if item.ID == row["instance_id"] {
			return item.Status
		}
	}
	return "MISSING"
}

func (q *request) checkRuntimeOperation() (any, error) {
	entry, err := q.runtimeOperations()
	if err != nil {
		return nil, err
	}
	return q.refreshRuntimeOperation(entry.(object))
}

func (q *request) refreshRuntimeOperation(row object) (any, error) {
	if err := q.authorize(operator, false); err != nil {
		return nil, err
	}
	target, err := q.dockerTarget()
	observed := "UNAVAILABLE"
	if err == nil {
		observed = q.observeRuntimeOperation(row, target)
	}
	return q.jobTransaction(func() (any, error) {
		if err := q.authorize(operator, true); err != nil {
			return nil, err
		}
		if observed != "UNAVAILABLE" && q.verifyDocker(target) != nil {
			observed = "UNAVAILABLE"
		}
		// A concurrent check may already have refreshed this observation.
		previous, _ := row["observed_at"].(int64)
		if _, err := q.exec(`update runtime_operations set observed=?,observed_at=?
			where id=? and server_id=? and observed_at is not distinct from ?`,
			observed, max(now(), previous+1), row["id"], row["server_id"], row["observed_at"]); err != nil {
			return nil, err
		}
		return q.operationOnServer(field(row, "server_id"), field(row, "id"))
	})
}
