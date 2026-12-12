package control

import (
	"database/sql"
	"encoding/json"
	"errors"
)

func (q *request) releaseVersionReport() (any, error) {
	_, service, err := q.protectionScope(false)
	if err != nil {
		return nil, err
	}
	id, err := resourceParam(q, "report")
	if err != nil {
		return nil, err
	}
	return q.readVersionReport(service, id)
}

func (q *request) readVersionReport(service, id string) (object, error) {
	var environment, counts, targets string
	var created, finished int64
	err := q.row("select environment_id, created_at, finished_at, counts_json, targets_json from service_version_reports where id=? and service_id=?", id, service).Scan(&environment, &created, &finished, &counts, &targets)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "找不到这次实机版本核对")
	}
	if err != nil {
		return nil, err
	}
	if !json.Valid([]byte(counts)) || !json.Valid([]byte(targets)) {
		return nil, errors.New("版本报告内容无效")
	}
	return object{"id": id, "environmentId": environment, "createdAt": created, "finishedAt": finished, "counts": json.RawMessage(counts), "targets": json.RawMessage(targets)}, nil
}
