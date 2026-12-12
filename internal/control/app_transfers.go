package control

import (
	"context"
	"database/sql"
	"errors"
)

// The preview records its actor and target endpoint before opening a task.
// Both confirmation implementations lock this row before examining task_id.
func (q *request) confirmAppTransfer() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var kind, server, actor, endpoint string
	var expires int64
	var previous sql.NullString
	err = q.row(`update docker_app_transfers set fingerprint=fingerprint where id=?
		returning kind,server_id,actor_id,endpoint,expires_at,task_id`, id).Scan(&kind, &server, &actor, &endpoint, &expires, &previous)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "预检不存在")
	}
	if err != nil {
		return nil, err
	}
	if actor != q.user.ID {
		return nil, reject(403, "只能确认自己的应用迁移预检")
	}
	if previous.Valid {
		return object{"taskId": previous.String}, nil
	}
	if expires <= now() {
		return nil, reject(409, "预检已过期")
	}
	targets, err := q.sshTargets([]string{server})
	if err != nil {
		return nil, err
	}
	if fleetEndpoint(targets[0]) != endpoint {
		return nil, reject(409, "服务器连接已变化，请重新预检")
	}
	var name string
	switch kind {
	case "BACKUP":
		name = "创建应用备份包"
	case "RESTORE":
		name = "跨机恢复应用"
	default:
		return nil, reject(409, "预检类型无效")
	}
	task, err := q.enqueueOperation(operationSubmission{
		kind: "APP_TRANSFER", name: name, confirmation: "app-transfer:" + id, targets: targets,
		payload: object{"appTransferId": id, "steps": []object{}, "strategy": "SEQUENTIAL", "maxParallel": 1, "failurePolicy": "STOP", "timeout": 1800},
	})
	if err != nil {
		return nil, err
	}
	if _, err = q.exec("update docker_app_transfers set task_id=? where id=?", task, id); err != nil {
		return nil, err
	}
	return object{"taskId": task}, q.audit("app-transfer.confirm", "task", task, object{"id": id, "kind": kind, "serverId": server})
}

func (q *request) transferContainers() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	targets, err := q.sshTargets([]string{id})
	if err != nil {
		return nil, err
	}
	target := targets[0]
	var result []map[string]any
	err = q.readDocker(target, func(ctx context.Context, reader *dockerReader) error {
		var err error
		result, err = reader.TransferContainers(ctx)
		return err
	})
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return nil, p
		}
		return nil, reject(409, "无法读取容器列表，请检查 SSH 连接、Docker 服务及访问权限")
	}
	return result, q.verifyDocker(target)
}

func (q *request) appTransfers() (any, error) {
	query := `select p.id,p.server_id as "serverId",p.kind,p.package_id as "packageId",t.id as "taskId",
		t.status,t.created_at as "createdAt",t.error_summary as error from docker_app_transfers p join tasks t on t.id=p.task_id`
	var args []any
	if task := q.URL.Query().Get("taskId"); task != "" {
		query += " where t.id=?"
		args = append(args, task)
	}
	return q.rows(query+" order by t.created_at desc,t.id limit 50", args...)
}

func (q *request) appTransferItems() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	return q.rows("select kind,name,status,detail from docker_app_transfer_items where plan_id=? order by updated_at,kind,name", id)
}
