package flowsteps

func init() {
	for _, d := range []struct{ name, label, input, output string }{
		{"START", "开始", "start", "parameters"}, {"END", "结束", "finish", "artifactIds"},
		{"LOG", "日志", "message", ""}, {"DELAY", "等待", "delaySeconds", "wakeAt"},
		{"CONDITION", "条件", "condition", "matched"}, {"SWITCH", "多路选择", "switch", "branchId"},
		{"PARALLEL", "并行", "", ""}, {"JOIN", "汇合", "", ""}, {"FLOW_CALL", "调用流程", "flowId", ""},
	} {
		s := base("flows", d.name, d.label, d.name)
		if d.input != "" {
			s.Inputs = []Field{field(d.input, "OBJECT")}
		}
		if d.output != "" {
			s.Outputs = []Field{field(d.output, "OBJECT")}
		}
		switch d.name {
		case "LOG":
			s.Inputs[0].Type = "TEXT"
		case "CONDITION":
			s.Outputs[0].Type = "BOOLEAN"
		case "SWITCH":
			s.Outputs[0].Type = "TEXT"
		case "DELAY":
			s.Inputs[0].Type = "NUMBER"
			s.Outputs[0].Type = "NUMBER"
			s.Timeout = 86400
			s.Recovery = "WAKE_AT"
		case "FLOW_CALL":
			s.Historical = true
			s.Recovery = "OBSERVE_CHILD"
		}
		register(s)
	}
}
