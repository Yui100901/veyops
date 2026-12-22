package control

import "encoding/json"

// A legacy adapter name is a presentation hint. The capability declares
// what can be done. Only a current, purpose-specific instance route says how.
type capabilityPolicy struct {
	ReportMode string `json:"reportMode,omitempty"`
	Automation bool   `json:"automation"`
	Approval   string `json:"approval,omitempty"`
	Timeout    int    `json:"timeoutSeconds,omitempty"`
	Receipt    string `json:"receipt,omitempty"`
	Retry      string `json:"retry,omitempty"`
}

func (c *nodeCapability) readPolicy(raw string) error {
	if err := json.Unmarshal([]byte(raw), &c.Policy); err != nil {
		return err
	}
	return c.validatePolicy()
}
func (c *nodeCapability) validatePolicy() error {
	p := &c.Policy
	if c.Direction == "REPORT" {
		if p.ReportMode == "" {
			p.ReportMode = "SNAPSHOT"
		}
		if p.ReportMode != "SNAPSHOT" && p.ReportMode != "DELTA" || *p != (capabilityPolicy{ReportMode: p.ReportMode}) {
			return reject(400, "属性能力仅可指定快照或增量模式")
		}
		return nil
	}
	if p.ReportMode != "" {
		return reject(400, "仅属性能力支持采样模式")
	}
	if c.Direction != "ACTION" || c.Builtin {
		if *p != (capabilityPolicy{}) {
			return reject(400, "上报和内置命令不接受设备动作策略")
		}
		return nil
	}
	if p.Approval == "" {
		p.Approval = "NONE"
	}
	if p.Retry == "" {
		p.Retry = "MANUAL_FAILED"
	}
	if p.Timeout == 0 {
		p.Timeout = 300
	}
	if p.Receipt == "" {
		p.Receipt = "REQUIRED"
	}
	if p.Approval != "NONE" && p.Approval != "INDEPENDENT" || p.Retry != "NEVER" && p.Retry != "MANUAL_FAILED" || p.Timeout < 1 || p.Timeout > 300 || p.Receipt != "REQUIRED" {
		return reject(400, "动作需业务回执，时限为 1–300 秒，仅能手动重试明确失败项")
	}
	return nil
}
