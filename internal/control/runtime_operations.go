package control

import (
	"time"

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
	// The remote command may have run before its worker stopped. Expire the
	// claim without dispatching another command or changing its observation.
	_, err = q.exec("update runtime_operations set status='UNCERTAIN' where server_id=? and status='PROCESSING' and created_at<?",
		server, now()-(150*time.Second).Milliseconds())
	if err != nil {
		return nil, err
	}

	const query = `select id,server_id,actor_id,type,instance_id,name,action,status,
		observed,observed_at,created_at,engine_id from runtime_operations where server_id=?`
	if operation == "" {
		return q.rows(query+" order by created_at desc,id desc limit 20", server)
	}
	rows, err := q.rows(query+" and id=?", server, operation)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "找不到该服务操作")
	}
	return rows[0], nil
}
