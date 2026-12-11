package control

import (
	"errors"
	"strings"

	"github.com/google/uuid"
)

var configurationLabels = map[string]string{
	"distribution": "Linux 发行版", "kernel": "内核版本", "architecture": "处理器架构", "processors": "在线逻辑 CPU 数",
	"memory": "物理内存总量（KiB）", "swap": "交换空间总量（KiB）", "cgroup": "cgroup 文件系统", "docker": "Docker Engine 版本", "compose": "Docker Compose 版本",
}

func (q *request) compareServerConfiguration() (any, error) {
	body, err := q.body("baselineId", "comparisonId")
	if err != nil {
		return nil, err
	}
	ids := []string{strings.ToLower(field(body, "baselineId")), strings.ToLower(field(body, "comparisonId"))}
	for _, id := range ids {
		if len(id) != 36 || uuid.Validate(id) != nil {
			return nil, reject(400, "服务器标识无效")
		}
	}
	if ids[0] == ids[1] {
		return nil, reject(400, "请选择两台不同的服务器")
	}
	hosts, err := q.fileRoster("", ids)
	if err != nil {
		var p *problem
		if errors.As(err, &p) && p.status == 400 {
			return nil, reject(404, "服务器不存在")
		}
		return nil, err
	}
	samples, err := q.sampleInspection(inspectionPlan{hosts: hosts})
	if err != nil {
		return nil, err
	}
	left, right := comparisonHost(samples[0]), comparisonHost(samples[1])
	rows := make([]object, 0, len(configurationFields))
	for _, key := range configurationFields {
		baseline := comparisonFact(left, samples[0], key)
		comparison := comparisonFact(right, samples[1], key)
		status := "UNKNOWN"
		if baseline != nil && comparison != nil {
			status = "DIFFERENT"
			if baseline == comparison {
				status = "EQUAL"
			}
		}
		rows = append(rows, object{"key": key, "label": configurationLabels[key], "baseline": baseline, "comparison": comparison, "status": status})
	}
	return q.write(operator, false, func(q *request) (any, error) {
		err := q.audit("server.configuration.compare", "server", ids[0], object{"comparisonId": ids[1], "baselineStatus": left["status"], "comparisonStatus": right["status"]})
		return object{"baseline": left, "comparison": right, "rows": rows}, err
	})
}

// The two-host view treats kernel and architecture as the minimum readable sample.
func comparisonHost(s configurationSample) object {
	host := object{"id": s.ID, "name": s.Name, "status": "UNAVAILABLE", "collectedAt": nil}
	if s.Facts["kernel"] != "" && s.Facts["architecture"] != "" {
		host["status"], host["collectedAt"] = "OK", s.At
	}
	return host
}

func comparisonFact(host object, s configurationSample, key string) any {
	if v, ok := s.Facts[key]; host["status"] == "OK" && ok {
		return v
	}
	return nil
}
