package control

import (
	"github.com/Yui100901/veyops/internal/flowsteps"
)

// Project references always read the original project layer, independently
// of start overrides. Do not expose the entire variable map or any secrets.
func (q *request) projectReadValues(project string, flow, env object) (object, error) {
	var rows []object
	values := object{}
	for _, raw := range items(flow["nodes"]) {
		node := obj(raw)
		for _, binding := range items(node["reads"]) {
			if at(binding, "from") != "PROJECT" {
				continue
			}
			if rows == nil {
				var err error
				rows, err = q.rows("select key,value_text from project_variables where project_id=? and is_secret=0 and credential_id is null", project)
				if err != nil {
					return nil, err
				}
			}
			key := field(obj(binding), "key")
			var row object
			for _, v := range rows {
				if v["key"] == key {
					row = v
					break
				}
			}
			v := row["value_text"]
			if !flowsteps.PublicKey(key) || !flowsteps.Scalar("TEXT", v) || flowsteps.Sensitive(v) || redactLogText(field(row, "value_text"), nil) != v {
				return validationIssue(flow, node, "reads", "项目变量不存在、已变为敏感值或超过长度上限"), nil
			}
			values[key] = v
		}
	}
	if env != nil && len(values) > 0 {
		env["projectInputs"] = values
	}
	return nil, nil
}
