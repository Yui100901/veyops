package control

import (
	"errors"
	"reflect"
)

// Request-local only. Never include physical paths, ownership tokens or SSH
// credentials in a public plan, a stored proposal or a worker command.
type needGraphArtifacts struct {
	selection artifactSelection
	params    []string
}

func (*needGraphArtifacts) Error() string { return "需要核对执行流输入产物" }

func (in graphStart) unavailableInput(param, reason string) error {
	message := "所选产物不可用，请重新选择版本。" + reason
	return &problem{status: 409, message: message, planIssue: object{
		"code": "ARTIFACT", "parameterId": param, "fieldId": param,
		"nodeId": in.flowID, "flowId": in.flowID, "message": message,
	}}
}

// The graph resolver has already converted logical IDs to unique instances
// in this project. Reuse the same evidence and fallback rules as the artifact
// picker. CURRENT outputs do not exist until the run executes.
func (q *request) graphArtifactInputs(in graphStart, src *controlRunSource, targets []string) error {
	var need needGraphArtifacts
	add := func(id, param string, pull bool) error {
		s, err := q.artifactSelection(id, in.project, nil, nil)
		if err != nil {
			return err
		}
		if len(s.Checks) != 1 {
			return in.unavailableInput(param, artifactMissing.Reason)
		}
		ev := s.Checks[0]
		if !pull {
			// A registry not pinned by this plan cannot supply a missing image.
			ev.Registry = nil
		}
		if ev.Physical["kind"] == "DOCKER_IMAGE" && need.selection.Destinations == nil {
			dest, err := q.graphTargets(targets)
			if err != nil && !unavailableArtifactHost(err) {
				return err
			}
			need.selection.Destinations = dest
		}
		need.selection.Checks = append(need.selection.Checks, ev)
		need.params = append(need.params, param)
		return nil
	}
	if src.history != nil {
		if err := add(field(src.history, "artifactId"), "workspaceArtifactId", false); err != nil {
			return err
		}
	}
	if src.artifacts != nil {
		for _, v := range src.artifacts.Inputs {
			if v.ArtifactID != "" {
				if err := add(v.ArtifactID, v.Parameter, v.Pull != nil); err != nil {
					return err
				}
			}
		}
	}
	if in.artifactPins != nil {
		if !reflect.DeepEqual(in.artifactPins, &need) {
			return reject(409, "产物或关联目标在校验期间发生变化，请重新预览")
		}
	} else if len(need.params) > 0 {
		return &need
	}
	return nil
}

func (q *request) probeGraphArtifacts(in graphStart, need *needGraphArtifacts) error {
	if q.tx != nil {
		return errors.New("产物实物校验必须在事务外发起")
	}
	if in.resourceGuard != nil {
		if err := in.resourceGuard(q); err != nil {
			return err
		}
	}
	checks, err := q.checkArtifactEvidence(need.selection, true)
	if err != nil {
		return err
	}
	for i, check := range checks {
		if check != artifactAvailable {
			return in.unavailableInput(need.params[i], check.Reason)
		}
	}
	return nil
}
