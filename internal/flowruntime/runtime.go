// Package flowruntime advances a frozen execution graph from durable node facts.
package flowruntime

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowjoin"
)

type Node struct{ ID, Type, Match string }
type Edge struct{ From, To, When string }
type Selection struct {
	Order    []string         `json:"order"`
	Selected []string         `json:"selected"`
	Incoming map[string][]int `json:"incoming"`
}

// Edges retain publication order. An unresolved condition keeps both exits
// possible until its producer has committed the value used for routing.
func Select(nodes []Node, edges []Edge) (Selection, error) {
	result := Selection{Incoming: make(map[string][]int), Selected: []string{}}
	byID := map[string]Node{}
	degree := map[string]int{}
	out := map[string][]int{}
	queue := []string{}
	for _, node := range nodes {
		if _, duplicate := byID[node.ID]; duplicate || node.ID == "" {
			return result, errors.New("重复或缺少节点 ID")
		}
		byID[node.ID] = node
		if node.Type == "START" {
			queue = append(queue, node.ID)
		}
	}
	if len(queue) != 1 {
		return result, errors.New("运行缺少唯一入口")
	}
	for i, edge := range edges {
		if _, ok := byID[edge.From]; !ok {
			return result, errors.New("上游节点不存在")
		}
		if _, ok := byID[edge.To]; !ok {
			return result, errors.New("下游节点不存在")
		}
		degree[edge.To]++
		out[edge.From] = append(out[edge.From], i)
	}
	if degree[queue[0]] != 0 {
		return result, errors.New("开始节点不能有入线")
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		node := byID[id]
		result.Order = append(result.Order, id)
		selected := node.Type == "START" || len(result.Incoming[id]) != 0
		if selected {
			result.Selected = append(result.Selected, id)
		}
		for _, index := range out[id] {
			e := edges[index]
			if selected && (e.When == "" || node.Match == "" || e.When == node.Match) {
				result.Incoming[e.To] = append(result.Incoming[e.To], index)
			}
			degree[e.To]--
			if degree[e.To] == 0 {
				queue = append(queue, e.To)
			}
		}
	}
	if len(result.Order) != len(nodes) {
		return result, errors.New("运行包含环或断开的节点")
	}
	for _, incoming := range result.Incoming {
		slices.Sort(incoming)
	}
	return result, nil
}

type State struct {
	Status   string `json:"status"`
	Finished bool   `json:"finished"`
}

func Outcome(statuses []string, cancelling, ready, endSucceeded bool) State {
	finished := len(statuses) > 0
	running := ready
	for _, s := range statuses {
		switch s {
		case "SUCCESS", "SKIPPED", "CANCELLED", "FAILED", "TIMED_OUT", "PARTIAL_FAILED", "NEEDS_ATTENTION":
		default:
			finished = false
		}
		running = running || s == "RUNNING" || s == "QUEUED"
	}
	if finished {
		for _, s := range []string{"NEEDS_ATTENTION", "TIMED_OUT", "FAILED", "PARTIAL_FAILED", "CANCELLED"} {
			if slices.Contains(statuses, s) {
				return State{s, true}
			}
		}
		if cancelling {
			return State{"CANCELLED", true}
		}
		if endSucceeded {
			return State{"SUCCESS", true}
		}
		return State{"FAILED", true}
	}
	if cancelling {
		return State{"CANCEL_REQUESTED", false}
	}
	if running {
		return State{"RUNNING", false}
	}
	return State{"WAITING", false}
}

// Only normalized, disjoint build subdirectories may share a live workspace.
func Available(candidate string, occupied []string) bool {
	safe := func(dir string) bool {
		return dir != "" && dir != "." && dir != ".." && !path.IsAbs(dir) && !strings.HasPrefix(dir, "../") && path.Clean(dir) == dir
	}
	for _, other := range occupied {
		if !safe(candidate) || !safe(other) || candidate == other || strings.HasPrefix(candidate, other+"/") || strings.HasPrefix(other, candidate+"/") {
			return false
		}
	}
	return true
}

type request struct {
	UpstreamStatus                  string
	Now                             int64
	Poll                            bool
	Finish                          Finish
	Dialect                         string
	Count                           int
	Op                              string
	Nodes                           []Node
	Edges                           []Edge
	Parents                         []flowjoin.Parent
	Statuses, Occupied              []string
	Directory                       string
	Cancelling, Ready, EndSucceeded bool
}

func Serve(in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4096), 4<<20)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		var req request
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil {
			return errors.New("执行图请求无效")
		}
		var v any
		switch req.Op {
		case "upstream-runs":
			v = upstreamCandidates(req.Dialect, req.UpstreamStatus)
		case "pump":
			if e := pump(lines, enc, req.Dialect, req.Now); e != nil {
				return e
			}
			v = true
		case "event", "slot", "checkpoint":
			ok, e := triggerWrite(borrowedTransaction(lines, enc), req.Dialect, req.Op, req.Poll)
			if e != nil {
				return e
			}
			v = ok
		case "admit":
			ok, e := admit(borrowedTransaction(lines, enc), req.Dialect)
			if e != nil {
				return e
			}
			v = ok
		case "finish":
			v = verifyFinish(req.Finish)
		case "enqueue":
			ok, err := enqueue(borrowedTransaction(lines, enc), req.Dialect, req.Count)
			if err != nil {
				return err
			}
			v = ok
		case "select":
			s, err := Select(req.Nodes, req.Edges)
			if err != nil {
				return err
			}
			v = s
		case "join":
			v = flowjoin.Evaluate(req.Parents)
		case "outcome":
			v = Outcome(req.Statuses, req.Cancelling, req.Ready, req.EndSucceeded)
		case "workspace":
			v = Available(req.Directory, req.Occupied)
		default:
			return errors.New("未知执行图操作")
		}
		if err := enc.Encode(v); err != nil {
			return err
		}
	}
	return lines.Err()
}
