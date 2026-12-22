// Package graphadvance advances frozen runs. Remote actions are committed as
// linked tasks and carried out only by the fenced worker.
package graphadvance

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

// ErrUnsupported leaves a run intact for its execution owner. In particular,
// an unrecognized action must not be interpreted as a successful control node.
var ErrUnsupported = errors.New("该执行流需要原执行服务处理")

type object = map[string]any

func obj(v any) object  { m, _ := v.(object); return m }
func text(v any) string { s, _ := v.(string); return s }
func list(v any) []any  { values, _ := v.([]any); return values }
func empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case []any:
		return len(t) == 0
	case object:
		return len(t) == 0
	}
	return false
}
func seconds(v any, max int64) int64 {
	n, ok := v.(float64)
	if !ok || n < 1 || n > float64(max) || float64(int64(n)) != n {
		return 0
	}
	return int64(n)
}

type route struct {
	pending     map[string]bool
	graph       []flowruntime.Node
	environment object
	commands    *commandSet
	flowruntime.Selection
	steps   map[string]flowsteps.Step
	nodes   map[string]object
	edges   []flowruntime.Edge
	matches map[string]string
	end     string
	simple  bool
}

// Select runs the same admission and deterministic branch selection at
// launch and after restart. The second result identifies the first selected
// decision that needs an input. Missing values on excluded paths do not
// prevent a default run.
func Select(flow, snapshot object) (flowruntime.Selection, string, error) {
	r, err := routing(flow, snapshot, false)
	if err != nil {
		return flowruntime.Selection{}, "", err
	}
	for _, id := range r.Selected {
		if match, decision := r.matches[id]; decision && match == "" && !r.pending[id] {
			return r.Selection, id, nil
		}
	}
	return r.Selection, "", nil
}

func routing(flow, snapshot object, resuming bool) (*route, error) {
	if flow == nil || snapshot == nil || (flow["model"] != nil && flow["model"] != "FLOW_V2") ||
		!empty(flow["outputBindings"]) || !empty(snapshot["deliveries"]) {
		return nil, ErrUnsupported
	}
	simple := obj(snapshot["simplified"])
	if (snapshot["simplified"] != nil && simple == nil) || simple["release"] != nil ||
		!empty(simple["imageOutputs"]) ||
		resuming && simple["sourceValidationOnly"] != nil || !empty(simple["composeArtifacts"]) || !plainFinish(obj(simple["finish"])) {
		return nil, ErrUnsupported
	}
	if !graphdraft.ValidReads(flow) {
		return nil, ErrUnsupported
	}
	commands, err := programs(flow, snapshot)
	if err != nil || commands != nil && simple["commandDigest"] != commands.digest() || commands == nil && simple["commandDigest"] != nil {
		return nil, ErrUnsupported
	}
	if commands == nil && (!empty(obj(simple["finish"])["images"]) || !empty(simple["pathArtifacts"]) || !empty(simple["artifactInputs"]) || !empty(obj(simple["finish"])["artifacts"]) || !empty(obj(simple["finish"])["pathArtifactDefinitionIds"])) {
		return nil, ErrUnsupported
	}
	r := &route{pending: map[string]bool{}, environment: obj(simple["environment"]), steps: map[string]flowsteps.Step{}, commands: commands, nodes: map[string]object{}, matches: map[string]string{}, simple: simple != nil}
	var nodes []flowruntime.Node
	for _, value := range list(flow["nodes"]) {
		node := obj(value)
		kind, id := text(node["type"]), text(node["id"])
		step, reason := flowsteps.Resolve(node, nil)
		if reason != "" || step.CheckSettings(node, true) != "" {
			return nil, ErrUnsupported
		}
		r.steps[id] = step
		switch step.Handler {
		case "START":
			start := obj(node["start"])
			if commands == nil && (!empty(start["artifacts"]) || start["workspaceRebuild"] == true) {
				return nil, ErrUnsupported
			}
			if start["release"] != nil || simple["serviceId"] != nil {
				release := obj(start["release"])
				service := text(simple["serviceId"])
				env := obj(obj(simple["environment"])["variables"])
				if flow["model"] != "FLOW_V2" || !plainConfig(release, "serviceId") || release["serviceId"] != service || len(service) != 36 || uuid.Validate(service) != nil || env["VEYOPS_SERVICE_ID"] != service {
					return nil, ErrUnsupported
				}
			}
		case "END":
			if r.end != "" || !empty(node["outputs"]) || commands == nil && (!empty(obj(node["finish"])["artifacts"]) || !empty(obj(node["finish"])["pathArtifactDefinitionIds"])) || !empty(obj(node["finish"])["images"]) || !plainFinish(obj(node["finish"])) {
				return nil, ErrUnsupported
			}
			r.end = id
		case "CONFIRM", "ITERATE":
			if graphdraft.WaitProblem(node, obj(simple["scheduling"])["timeoutSeconds"]) != "" {
				return nil, ErrUnsupported
			}
			r.pending[id] = true
		case "DELAY":
			if seconds(node["delaySeconds"], 86400) == 0 {
				return nil, ErrUnsupported
			}
		case "APPROVAL", "SOURCE_REVIEW":
			if kind == "SOURCE_REVIEW" && (commands == nil || len(commands.Checkouts) == 0 || commands.History != nil || flow["model"] != "FLOW_V2") {
				return nil, ErrUnsupported
			}
			config := obj(node["approval"])
			if config["releaseNodeId"] != nil || config["buildNodeId"] != nil || (config["timeoutSeconds"] != nil && seconds(config["timeoutSeconds"], 604800) == 0) {
				return nil, ErrUnsupported
			}
		case "CONDITION", "SWITCH":
			r.pending[id] = len(list(node["reads"])) > 0
			match, err := branch(flow, node, snapshot)
			if err != nil {
				return nil, err
			}
			r.matches[id] = match
		case "FLOW_CALL":
			// Only a previously linked child can be observed. Creating a child
			// requires validation against its own frozen resource bindings.
			if !resuming || text(node["flowId"]) == "" || !empty(node["outputs"]) {
				return nil, ErrUnsupported
			}
		case "LOG", "PARALLEL", "JOIN", "REMOTE", "PURE", "RESOURCE":
		default:
			return nil, ErrUnsupported
		}
		nodes = append(nodes, flowruntime.Node{ID: id, Type: kind, Match: r.matches[id]})
		r.nodes[id] = node
	}
	if r.end == "" {
		return nil, ErrUnsupported
	}
	for _, edge := range list(flow["edges"]) {
		e := obj(edge)
		r.edges = append(r.edges, flowruntime.Edge{From: text(e["from"]), To: text(e["to"]), When: text(e["when"])})
	}
	for _, n := range nodes {
		for _, outlet := range flowsteps.Outlets(n.Type) {
			if !slices.ContainsFunc(r.edges, func(edge flowruntime.Edge) bool { return edge.From == n.ID && edge.When == outlet }) {
				return nil, ErrUnsupported
			}
		}
	}
	r.graph = nodes
	err = r.reselect()
	if err != nil {
		return nil, ErrUnsupported
	}
	return r, nil
}

func plainFinish(f object) bool {
	return f["requireRelease"] == nil && f["workspaceDefinitionId"] == nil &&
		empty(f["services"])
}

// The input is frozen. A missing value remains unresolved (the condition
// fails when reached), and no unselected branch is eagerly executed.
func branch(flow, node, snapshot object) (string, error) {
	if len(list(node["reads"])) > 0 {
		return "", nil
	}
	config := obj(node["condition"])
	cases := obj(node["branch"])
	sw := obj(node["switch"])
	// Require exactly one matching condition shape before looking at its
	// values. A damaged publication must never cause a fabricated switch index.
	switch {
	case node["type"] == "SWITCH" && sw != nil && node["condition"] == nil && node["branch"] == nil:
		config = sw
	case node["type"] == "CONDITION" && cases != nil && node["condition"] == nil && node["switch"] == nil:
		config = cases
	case node["type"] == "CONDITION" && config != nil && node["branch"] == nil && node["switch"] == nil:
	default:
		return "", ErrUnsupported
	}
	inputs := obj(snapshot["inputs"])
	value := inputs["value"]
	insensitive := false
	factsResolved := false
	if flow["model"] == "FLOW_V2" {
		if fact := text(config["targetFact"]); fact != "" {
			facts := obj(obj(snapshot["simplified"])["targetFacts"])
			factsResolved = facts != nil
			value = facts[fact]
		} else if key := text(config["parameterKey"]); key != "" {
			value = obj(inputs["parameters"])[key]
		}
	} else {
		id := text(node["id"])
		compiled := obj(obj(obj(flow["compiled"])["nodes"])[id])
		binding := obj(obj(compiled["inputBindings"])["value"])
		if binding == nil {
			binding = obj(obj(obj(flow["inputBindings"])[id])["value"])
		}
		if binding != nil {
			switch binding["kind"] {
			case "VALUE":
				value = binding["value"]
			case "INPUT":
				value = obj(inputs["parameters"])[text(binding["fieldId"])]
			default:
				return "", ErrUnsupported
			}
			if value == nil {
				return "", ErrUnsupported
			}
		} else if cases != nil {
			return "", ErrUnsupported
		} else if config["key"] == "commitSha" {
			value = inputs["commitSha"]
			if value == nil {
				value = obj(snapshot["trigger"])["commitSha"]
			}
			if text(value) == "" {
				return "", ErrUnsupported
			}
			insensitive = true
		}
	}
	if value == nil && flow["model"] == "FLOW_V2" && !factsResolved {
		return "", nil
	}
	var ordinary string
	switch v := value.(type) {
	case string:
		ordinary = v
	case float64:
		// JSON number encoding follows ECMAScript notation at the exponent boundaries.
		encoded, err := json.Marshal(v)
		if err != nil {
			return "", ErrUnsupported
		}
		ordinary = string(encoded)
	case bool:
		ordinary = strconv.FormatBool(v)
	case nil: // Legacy conditions compare undefined as a non-match.
	default:
		return "", ErrUnsupported
	}
	matches := func(candidate any) bool {
		raw, ok := candidate.(string)
		return ok && value != nil && (raw == ordinary || insensitive && strings.EqualFold(raw, ordinary))
	}
	if node["type"] == "CONDITION" && cases == nil && sw == nil {
		if _, ok := config["value"].(string); !ok {
			return "", ErrUnsupported
		}
		if matches(config["value"]) {
			return "TRUE", nil
		}
		return "FALSE", nil
	}
	if len(list(config["cases"])) == 0 {
		return "", ErrUnsupported
	}
	for i, v := range list(config["cases"]) {
		if cases != nil {
			if text(obj(v)["id"]) == "" {
				return "", ErrUnsupported
			}
			if matches(obj(v)["value"]) {
				return "CASE:" + text(obj(v)["id"]), nil
			}
		} else if sw != nil && matches(v) {
			return "CASE:" + strconv.Itoa(i), nil
		}
	}
	return "DEFAULT", nil
}

func branchResult(node object, match string) (string, object) {
	if node["branch"] != nil {
		if match == "DEFAULT" {
			return "未命中匹配值，进入默认分支。", object{"matched": false, "branchId": match}
		}
		return "规则命中，进入对应分支。", object{"matched": true, "branchId": match}
	}
	if node["type"] == "CONDITION" {
		if match == "TRUE" {
			return "条件命中，进入成立分支。", object{"matched": true}
		}
		return "条件未命中，进入不成立分支。", object{"matched": false}
	}
	if match == "DEFAULT" {
		return "未命中匹配值，进入默认分支。", object{"matched": "DEFAULT", "branchId": "DEFAULT"}
	}
	i, _ := strconv.Atoi(strings.TrimPrefix(match, "CASE:"))
	v := text(list(obj(node["switch"])["cases"])[i])
	return "多分支匹配成功。", object{"matched": match, "branchId": fmt.Sprintf("CASE:%x", sha256.Sum256([]byte(v)))}
}
