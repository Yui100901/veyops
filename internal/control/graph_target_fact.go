package control

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
)

// Each lookup is scoped to one preview/submission, one server and the
// selected decision. Unreachable conditions must never initiate SSH.
type graphFactRequest struct {
	target, node object
	binding      string
}
type needGraphFacts map[string]graphFactRequest

func (needGraphFacts) Error() string { return "需要读取执行服务器系统信息" }

type graphFactPin struct {
	binding string
	facts   object
	err     error
}
type graphFactPins map[string]graphFactPin

func graphFact(node object) string {
	for _, kind := range []string{"condition", "branch", "switch"} {
		if fact := field(obj(node[kind]), "targetFact"); fact != "" {
			return fact
		}
	}
	return ""
}
func hasGraphFacts(flow object) bool {
	for _, n := range items(flow["nodes"]) {
		if graphFact(obj(n)) != "" {
			return true
		}
	}
	return false
}

// Layout-only edits update node positions on a published version. They
// change neither the approved actions nor the target fact being requested.
func graphFactFlowHash(flow object) string {
	execution := maps.Clone(flow)
	nodes := make([]any, 0, len(items(flow["nodes"])))
	for _, raw := range items(flow["nodes"]) {
		node := maps.Clone(obj(raw))
		delete(node, "position")
		nodes = append(nodes, node)
	}
	execution["nodes"] = nodes
	return selectionHash(execution)
}

// First select using known input values. Select a second time only if an
// actual target-dependent node was reachable. An empty completed probe
// resolves to a non-match/default, distinct from an unresolved decision.
func selectWithTargetFacts(in graphStart, flow, target, snapshot object) (flowruntime.Selection, string, error) {
	selection, missing, err := graphadvance.Select(flow, snapshot)
	if err != nil {
		return selection, "", controlRunUnavailable()
	}
	if !hasGraphFacts(flow) {
		return selection, missing, nil
	}
	for _, id := range selection.Selected {
		n := findObject(items(flow["nodes"]), "id", id)
		if graphFact(n) == "" {
			continue
		}
		server := field(target, "id")
		request := graphFactRequest{target: target, node: n, binding: selectionHash([]any{in.project, in.version, in.flowID, graphFactFlowHash(flow), target, id})}
		if in.gitValidation {
			if in.factRequests != nil {
				in.factRequests[server] = request
			}
			if missing == id {
				missing = ""
			}
			return selection, missing, nil
		}
		if in.factPins == nil && in.triggerType == "" {
			return selection, "", needGraphFacts{server: request}
		}
		pin, ok := in.factPins[server]
		if !ok || pin.binding != request.binding {
			return selection, "", reject(409, "目标服务器或执行配置已变化，请重新预览")
		}
		if pin.err != nil {
			return selection, "", pin.err
		}
		obj(snapshot["simplified"])["targetFacts"] = pin.facts
		selection, missing, err = graphadvance.Select(flow, snapshot)
		if err != nil {
			return selection, "", controlRunUnavailable()
		}
		break
	}
	return selection, missing, nil
}

func (q *request) resolveGraphFacts(in graphStart, needs needGraphFacts) (graphFactPins, error) {
	if q.tx != nil {
		return nil, errors.New("目标系统探查必须在事务外发起")
	}
	if len(needs) > 100 {
		return nil, reject(400, "执行服务器清单无效")
	}
	jobs := make(chan string, len(needs))
	for id := range needs {
		jobs <- id
	}
	close(jobs)
	pins := graphFactPins{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range min(4, len(needs)) {
		wg.Go(func() {
			for id := range jobs {
				ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
				child := *q
				child.Request = q.Request.WithContext(ctx)
				pin := child.graphFactTarget(in, id, needs[id])
				cancel()
				mu.Lock()
				pins[id] = pin
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return pins, q.Context().Err()
}
func (q *request) graphFactTarget(in graphStart, id string, r graphFactRequest) graphFactPin {
	pin := graphFactPin{binding: r.binding}
	var t sshTarget
	if err := json.Unmarshal([]byte(encode(r.target)), &t); err != nil || t.ID != id || t.Nonce == "" {
		pin.err = reject(409, "执行服务器身份无效")
		return pin
	}
	check := func() error {
		if in.triggerType != "" {
			if err := q.checkTriggerProbe(in, id, t.Nonce); err != nil {
				return err
			}
		} else if err := q.authorize(operator, false); err != nil {
			return err
		}
		targets, err := q.graphTargets([]string{id})
		if err != nil || targets[0] != t {
			return reject(409, "执行服务器连接已变化，请重新预览")
		}
		if in.resourceGuard != nil {
			return in.resourceGuard(q)
		}
		return nil
	}
	if pin.err = check(); pin.err != nil {
		return pin
	}
	release, err := q.api.Connections.Acquire(q.Context(), net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err == nil {
		defer release()
		err = q.withDockerSSH(q.Context(), t, func(client *transport.SSHClient) error {
			if err := check(); err != nil {
				return err
			}
			facts, err := taskworker.ReadTargetFacts(client)
			if err != nil {
				return err
			}
			pin.facts = object{}
			for k, v := range facts {
				pin.facts[k] = v
			}
			return check()
		})
	}
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			pin.err = p
			return pin
		}
		msg := "无法读取服务器「" + t.Name + "」的系统信息"
		pin.err = &problem{status: 400, message: msg, planIssue: object{"code": "BUILD_TARGET", "flowId": in.flowID, "nodeId": r.node["id"], "nodeName": r.node["name"], "message": msg}}
	}
	return pin
}
