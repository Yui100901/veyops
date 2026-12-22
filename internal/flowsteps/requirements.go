package flowsteps

// Requirements describes a single compiled entry, never the entire canvas.
// All paths that could run must be provisioned. A configured execution server
// remains an explicit placement request for existing templates/automations.
type Requirements struct {
	Server     bool `json:"server"`
	Workspace  bool `json:"workspace"`
	Repository bool `json:"repository"`
	Artifact   bool `json:"artifact"`
	Release    bool `json:"release"`
}

func list(m Object, k string) []any { v, _ := m[k].([]any); return v }
func Needs(flow Object) Requirements {
	var r Requirements
	for _, raw := range list(flow, "nodes") {
		n := obj(raw)
		step, reason := Resolve(n, nil)
		if reason != "" {
			r.Server = true
			continue
		}
		for _, resource := range step.Resources {
			switch resource {
			case "SERVER":
				r.Server = true
			case "WORKSPACE":
				r.Workspace = true
			case "REPOSITORY":
				r.Repository = true
			case "ARTIFACT":
				r.Artifact = true
			case "RELEASE":
				r.Release = true
			}
		}
		for _, k := range []string{"condition", "branch", "switch"} {
			if obj(n[k])["targetFact"] != nil {
				r.Server = true
			}
		}
		if step.Type == "START" {
			config := obj(n["start"])
			if len(obj(config["execution"])) > 0 {
				r.Server = true
			}
			if len(list(config, "sources")) > 0 || config["dotenv"] != nil {
				r.Repository = true
			}
			for _, v := range list(config, "environmentEntries") {
				if obj(v)["kind"] == "FILE" {
					r.Repository = true
				}
			}
			if len(list(config, "artifacts")) > 0 || config["workspaceRebuild"] == true {
				r.Artifact = true
			}
			if config["environmentRoleId"] != nil || config["release"] != nil || config["deployment"] != nil {
				r.Release = true
			}
		}
		if step.Type == "END" {
			finish := obj(n["finish"])
			if len(list(finish, "artifacts")) > 0 || len(list(finish, "images")) > 0 || len(list(finish, "pathArtifactDefinitionIds")) > 0 || finish["saveWorkspace"] == true || finish["workspaceDefinitionId"] != nil {
				r.Artifact = true
			}
			if len(list(finish, "services")) > 0 || finish["requireRelease"] == true {
				r.Release = true
			}
		}
	}
	r.Workspace = r.Workspace || r.Repository || r.Artifact || r.Release
	r.Server = r.Server || r.Workspace
	return r
}
