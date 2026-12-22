package flowsteps

// Queries read an authorized projection of the local observations. Quality
// is a first-class output, including when no sample is available.
func init() {
	for _, d := range []struct{ provider, name, label string }{
		{"telemetry", "READ_PROPERTY", "读取节点属性"}, {"telemetry", "QUERY_METRIC", "统计指标"}, {"logs", "QUERY_LOGS", "查询异常日志"},
	} {
		s := base(d.provider, d.name, d.label, "RESOURCE")
		s.Editor = "QUERY"
		s.Resources = []string{"NODE"}
		s.Effect = "READ"
		s.Permissions = append(s.Permissions, "resource.read")
		s.Inputs = []Field{field("resourceQuery", "OBJECT")}
		s.Outputs = []Field{field("quality", "TEXT"), field("observedAt", "NUMBER"), field("unit", "TEXT"), field("freshness", "TEXT"), field("count", "NUMBER"), field("number", "NUMBER")}
		if d.name == "READ_PROPERTY" {
			s.Outputs = append(s.Outputs, field("boolean", "BOOLEAN"), field("text", "TEXT"))
		}
		s.Validate = func(n Object, _ int) (string, string) {
			if obj(n["resourceQuery"]) == nil {
				return "resourceQuery", "请选择已授权的数据源"
			}
			return "", ""
		}
		register(s)
	}
	for _, d := range []struct{ name, label string }{{"OPEN_ALERT", "创建站内告警"}, {"RESOLVE_ALERT", "恢复站内告警"}, {"NOTIFY", "发送站内通知"}} {
		s := base("notifications", d.name, d.label, "RESOURCE")
		s.Editor = "SIGNAL"
		s.Resources = []string{"NODE"}
		s.Effect = "INBOX"
		s.Permissions = append(s.Permissions, "resource.notify")
		s.Inputs = []Field{field("resourceSignal", "OBJECT")}
		s.Outputs = []Field{field("disposition", "TEXT"), field("delivered", "NUMBER"), field("alertId", "TEXT")}
		s.Validate = func(n Object, _ int) (string, string) {
			if obj(n["resourceSignal"]) == nil {
				return "resourceSignal", "请绑定查询证据和站内接收人"
			}
			return "", ""
		}
		register(s)
	}
}
