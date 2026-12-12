package control

import (
	"errors"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

// FLOW_V2 retains only the optional service identity. Do not turn a legacy
// managed release into an ordinary command by discarding its other fields.
func (q *request) bindGraphService(project string, config, env object) error {
	if config["release"] == nil {
		return nil
	}
	release := obj(config["release"])
	service := field(release, "serviceId")
	if !known(release, "serviceId") || len(service) != 36 || uuid.Validate(service) != nil {
		return reject(400, "发布仅支持关联一个项目服务，请重新发布执行流")
	}
	var ids []string
	for _, entry := range items(config["artifacts"]) {
		ids = append(ids, field(obj(entry), "artifactDefinitionId"))
	}
	slug, runtime, err := taskworker.CheckGraphService(q.Context(), q.db(), project, service, ids)
	if errors.Is(err, taskworker.ErrLease) {
		return reject(409, "请核对项目服务状态及其关联的输入产物")
	}
	if err != nil {
		return err
	}
	variables := obj(env["variables"])
	variables["VEYOPS_SERVICE_ID"], variables["VEYOPS_SERVICE_SLUG"], variables["VEYOPS_SERVICE_RUNTIME_NAME"] = service, slug, runtime
	for _, key := range []string{"VEYOPS_SERVICE_ID", "VEYOPS_SERVICE_RUNTIME_NAME", "VEYOPS_SERVICE_SLUG"} {
		env["variableSources"] = append(items(env["variableSources"]), object{"key": key, "source": "SYSTEM", "isSecret": false})
	}
	return nil
}
