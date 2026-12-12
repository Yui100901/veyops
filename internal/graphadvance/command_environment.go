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
	if sources := cmds.checkoutOutput(); len(sources) > 0 {
		if sha := text(sources[0]["commitSha"]); sha != "" {
			vars["VEYOPS_GIT_COMMIT_SHA"] = sha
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
