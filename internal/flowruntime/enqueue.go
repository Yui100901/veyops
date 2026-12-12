package flowruntime

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
)

// The graph and trigger domains share the caller's write transaction with
// credential, resource, audit and batch checks. Values are bound locally: the
// frozen inputs and dispatch payloads never have to pass through the helper.
type command struct {
	SQL  string   `json:"sql"`
	Keys []string `json:"keys"`
}
type transaction func(command) (int, error)

func borrowedTransaction(in *bufio.Scanner, out *json.Encoder) transaction {
	return func(c command) (int, error) {
		if err := out.Encode(struct {
			Write command `json:"write"`
		}{c}); err != nil {
			return 0, err
		}
		if !in.Scan() {
			return 0, errors.New("执行图事务已中断")
		}
		var reply struct{ Affected *int }
		if err := json.Unmarshal(in.Bytes(), &reply); err != nil || reply.Affected == nil || *reply.Affected < 0 {
			return 0, errors.New("执行图事务回执无效")
		}
		return *reply.Affected, nil
	}
}

var runColumns = []string{"id", "project_id", "graph_id", "version", "flow_id", "flow_name", "created_by", "parent_run_id", "trigger_type", "idempotency_key", "request_hash", "configuration_hash", "inputs_json", "execution_server_id", "created_at", "status"}
var nodeColumns = []string{"id", "run_id", "node_id", "node_type", "name", "position", "status", "finished_at", "dispatch_json", "log"}

// Row insertion wins the idempotency key before any node, event or audit is
// attached. A partial seed or disconnected client aborts the enclosing transaction.
func enqueue(tx transaction, dialect string, count int) (bool, error) {
	if count < 1 {
		return false, errors.New("发布的执行流没有节点")
	}
	var run, nodes string
	switch dialect {
	case "postgres":
		run = "SELECT " + strings.Join(runColumns, ",") + " FROM jsonb_populate_record(NULL::execution_flow_runs,CAST($1 AS jsonb))"
		nodes = "SELECT " + strings.Join(nodeColumns, ",") + " FROM jsonb_populate_recordset(NULL::execution_node_runs,CAST($1 AS jsonb))"
	case "sqlite":
		fields := func(names []string, src string) string {
			exprs := make([]string, len(names))
			for i, k := range names {
				exprs[i] = "json_extract(" + src + ", '$." + k + "')"
			}
			return strings.Join(exprs, ",")
		}
		run = "SELECT " + fields(runColumns, "input.doc") + " FROM (SELECT ? AS doc) AS input WHERE true"
		nodes = "SELECT " + fields(nodeColumns, "value") + " FROM json_each(?)"
	default:
		return false, errors.New("执行图数据库类型无效")
	}
	n, err := tx(command{"INSERT INTO execution_flow_runs(" + strings.Join(runColumns, ",") + ") " + run + " ON CONFLICT(project_id,created_by,idempotency_key) DO NOTHING", []string{"run"}})
	if err != nil || n == 0 {
		return false, err
	}
	n, err = tx(command{"INSERT INTO execution_node_runs(" + strings.Join(nodeColumns, ",") + ") " + nodes, []string{"nodes"}})
	if err != nil {
		return false, err
	}
	if n != count {
		return false, errors.New("执行节点登记不完整")
	}
	return true, nil
}
