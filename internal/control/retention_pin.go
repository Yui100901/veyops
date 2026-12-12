package control

func (q *request) pinArtifact() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	input, err := q.body("pinned")
	if err != nil {
		return nil, err
	}
	pinned, ok := input["pinned"].(bool)
	if !ok {
		return nil, reject(400, "固定状态必须是布尔值")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	rows, err := q.rows("select id,temporary_root_id from artifacts where (id=? or logical_artifact_id=?) and lifecycle_state<>'DELETED' order by id", id, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "产物不存在或已清理")
	}
	var pinnedAt any
	action := "artifact.unpin"
	if pinned {
		pinnedAt = now()
		action = "artifact.pin"
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row["temporary_root_id"] != nil {
			return nil, reject(409, "运行临时产物随本次运行保留，不能单独固定")
		}
		instance := field(row, "id")
		result, err := q.exec("update artifacts set pinned_at=? where id=? and lifecycle_state='ACTIVE' and (pruned_at is null or storage_type='REGISTRY_IMAGE')", pinnedAt, instance)
		if err != nil {
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count != 1 {
			return nil, reject(409, "构建产物不存在或归档已清理")
		}
		ids = append(ids, instance)
	}
	if err = q.audit(action, "artifact", id, object{"instanceIds": ids}); err != nil {
		return nil, err
	}
	return object{"id": id, "pinnedAt": pinnedAt}, nil
}
