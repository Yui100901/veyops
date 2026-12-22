package flowsteps

// A resource step names a business contract, never a credential or transport.
// Its owner revalidates the grant and binding at the point of use.
func init() {
	s := base("actions", "RESOURCE_ACTION", "执行资源行为", "RESOURCE")
	s.Editor = "RESOURCE"
	s.Resources = []string{"NODE"}
	s.Permissions = append(s.Permissions, "resource.control")
	s.Recovery = "OBSERVE_TASK"
	s.Effect = "DEVICE"
	s.Timeout = 604800
	s.Inputs = []Field{field("resourceAction", "OBJECT")}
	s.Outputs = []Field{field("taskId", "TEXT"), field("status", "TEXT"), field("allSucceeded", "BOOLEAN"),
		field("total", "NUMBER"), field("success", "NUMBER"), field("failed", "NUMBER"), field("cancelled", "NUMBER"), field("uncertain", "NUMBER"),
		{Key: "number", Label: "单节点数值结果", Type: "NUMBER"}, {Key: "text", Label: "单节点文本结果", Type: "TEXT"}, {Key: "boolean", Label: "单节点开关结果", Type: "BOOLEAN"}}
	s.Validate = func(n Object, _ int) (string, string) {
		if obj(n["resourceAction"]) == nil {
			return "resourceAction", "请选择已授权的资源行为"
		}
		return "", ""
	}
	register(s)
}
