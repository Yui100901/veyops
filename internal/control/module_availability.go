package control

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Yui100901/veyops/internal/modules"
)

// Health is observational: no credential decryption, outbound connection,
// model call or implicit activation when a client opens the console.
type ModuleAvailability struct {
	State  string `json:"state"`
	Advice string `json:"advice,omitempty"`
}

func (q *request) ModuleHealth() map[string]ModuleAvailability {
	out := map[string]ModuleAvailability{}
	for _, d := range modules.Definitions() {
		switch {
		case !q.api.Plan.Installed(d.ID):
			out[d.ID] = ModuleAvailability{"NOT_INSTALLED", "请先由部署管理员修改安装清单"}
		case q.api.Plan.Draining(d.ID):
			out[d.ID] = ModuleAvailability{"DRAINING", "正在等待已发送操作的回执，已停止新增派发"}
		case !q.api.Plan.Has(d.ID):
			out[d.ID] = ModuleAvailability{"DISABLED", "已安装，尚未启用"}
		default:
			out[d.ID] = ModuleAvailability{State: "READY"}
		}
	}
	if q.api.Plan.Has("wss") && !q.api.socketListening.Load() {
		out["wss"] = ModuleAvailability{"UNCONFIGURED", "请配置设备监听地址、证书和私钥"}
	}
	if q.api.Plan.Has("mqtt") {
		out["mqtt"] = q.brokerAvailability()
	}
	if q.api.Plan.Has("ai") {
		out["ai"] = q.modelAvailability()
	}
	return out
}
func (q *request) brokerAvailability() ModuleAvailability {
	unavailable := ModuleAvailability{"DEGRADED", "检查 Broker 连接配置、证书和凭据"}
	rows, err := q.db().QueryContext(q.Context(), "select id from node_endpoints where protocol='MQTT' and status='ACTIVE'")
	if err != nil {
		return unavailable
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil || q.api.mqtt.State(id).State != "ONLINE" {
			return unavailable
		}
		total++
	}
	if rows.Err() != nil {
		return unavailable
	}
	if total == 0 {
		return ModuleAvailability{"UNCONFIGURED", "可选，在节点接入中配置外部 Broker"}
	}
	return ModuleAvailability{State: "READY"}
}
func agentScript() string {
	if path := os.Getenv("VEYOPS_AI_AGENT_ENTRY"); path != "" {
		return path
	}
	return filepath.Join("apps", "agent", "dist", "worker.js")
}
func (q *request) modelAvailability() ModuleAvailability {
	missing := ModuleAvailability{"UNCONFIGURED", "需要可选 Agent 运行时、脚本和已启用的模型服务"}
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" {
		return missing
	}
	if _, err := exec.LookPath("node"); err != nil {
		return missing
	}
	if info, err := os.Stat(agentScript()); err != nil || !info.Mode().IsRegular() {
		return missing
	}
	var ok bool
	if e := q.row("select exists(select 1 from ai_providers p join credentials c on c.id=p.credential_id where p.enabled=1 and c.type='API_KEY' and c.status='ACTIVE')").Scan(&ok); e != nil {
		return ModuleAvailability{"DEGRADED", "请检查模型配置和数据库"}
	}
	if !ok {
		return missing
	}
	return ModuleAvailability{State: "READY"}
}
