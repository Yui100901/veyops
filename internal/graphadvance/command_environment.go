package graphadvance

import (
	"maps"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/taskworker"
)

// The runtime IDs and event are known only after confirmation. Keep the
// reviewed workspace immutable across siblings and restore the original
// checkout SHA for a historical workspace, independently of the trigger.
func (run *execution) commandWorkspace() taskworker.CanvasWorkspace {
	cmds := run.route.commands
	w := cmds.Workspace
	vars := maps.Clone(w.Variables)
	if vars == nil {
		vars = map[string]string{}
	}
	if w.ServiceID != "" {
		vars["VEYOPS_SERVICE_ID"] = w.ServiceID
	}
	vars["VEYOPS_FLOW_RUN_ID"] = run.id
	vars["VEYOPS_IMAGE_TAG"] = "run-" + run.id
	put := func(key, value string) {
		if value != "" && !strings.ContainsRune(value, 0) {
			vars["VEYOPS_"+key] = value
		}
	}
	put("FLOW_ID", run.flow)
	put("FLOW_NAME", run.flowName)
	put("ENVIRONMENT_ID", run.environmentID)
	if run.version > 0 {
		put("GRAPH_VERSION", strconv.FormatInt(run.version, 10))
	}
	if run.number > 0 {
		put("RUN_NUMBER", strconv.FormatInt(run.number, 10))
	}
	if run.project != "" && run.id != "" {
		put("RUN_URL", "#/projects/"+run.project+"/execution-graph?run="+run.id)
	}
	if run.trigger == nil {
		put("TRIGGER_TYPE", "MANUAL")
	} else {
		put("TRIGGER_TYPE", text(run.trigger["kind"]))
		put("UPSTREAM_RUN_ID", text(run.trigger["upstreamRunId"]))
	}
	for i, source := range cmds.checkoutOutput() {
		prefix := "GIT_" + strconv.Itoa(i+1) + "_"
		ref, sha := text(source["ref"]), text(source["commitSha"])
		put(prefix+"COMMIT_SHA", sha)
		put(prefix+"REF", ref)
		put(prefix+"REPOSITORY_ID", text(source["repositoryId"]))
		put(prefix+"DIRECTORY", text(source["directory"]))
		if i == 0 {
			put("GIT_COMMIT_SHA", sha)
			put("GIT_REF", ref)
			if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
				put("GIT_BRANCH", branch)
			}
			if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
				put("GIT_TAG", tag)
			}
		}
	}
	for field, name := range map[string]string{
		"triggeredAt": "VEYOPS_TRIGGERED_AT", "commitSha": "VEYOPS_TRIGGER_COMMIT_SHA",
		"ref": "VEYOPS_TRIGGER_REF", "eventId": "VEYOPS_TRIGGER_EVENT_ID",
	} {
		switch value := run.trigger[field].(type) {
		case string:
			if len(value) <= 500 && !strings.ContainsRune(value, 0) {
				vars[name] = value
			}
		case float64:
			vars[name] = strconv.FormatFloat(value, 'f', -1, 64)
		}
	}
	w.Variables = vars
	return w
}
