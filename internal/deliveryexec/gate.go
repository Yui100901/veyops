package deliveryexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

type GateRequest struct {
	RunID, NodeID, ConfigurationHash, NodeType, ActorID, Decision string
	Expected                                                      *string
	Waiting                                                       map[string]any
	Now, ExpiresAt                                                int64
}

type GateResult struct {
	Status  string         `json:"status"`
	Summary string         `json:"summary"`
	Output  map[string]any `json:"output,omitempty"`
	Expired bool           `json:"expired,omitempty"`
}

// GateHash matches the GraphGateScope hash used by the web API. Scope keys
// are schema-defined ASCII names or server UUIDs and sort recursively.
func GateHash(run, node, configuration string, scope map[string]any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode([]any{run, node, configuration, scope}); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte{10}))), nil
}

// The caller holds the run row lock through this decision and its audit write.
func DecideGate(p GateRequest) (GateResult, error) {
	if p.NodeType != "APPROVAL" && p.NodeType != "SOURCE_REVIEW" || p.ActorID == "" || p.RunID == "" || p.NodeID == "" || (p.Decision != "APPROVE" && p.Decision != "REJECT") {
		return GateResult{}, errors.New("审批请求无效")
	}
	if p.Now >= p.ExpiresAt {
		return GateResult{Expired: true}, nil
	}
	scope, _ := p.Waiting["scope"].(map[string]any)
	recorded, present := p.Waiting["scopeHash"]
	if present != (p.Expected != nil) || (present && recorded != *p.Expected) {
		return GateResult{}, errors.New("审批范围已变化，请重新核对")
	}
	if scope != nil {
		hash, err := GateHash(p.RunID, p.NodeID, p.ConfigurationHash, scope)
		if err != nil {
			return GateResult{}, err
		}
		if p.Expected == nil || hash != *p.Expected {
			return GateResult{}, errors.New("审批与固定的配置、来源或发布目标不符")
		}
	}
	if p.NodeType == "SOURCE_REVIEW" && scope["kind"] != "SOURCE_REVIEW" {
		return GateResult{}, errors.New("源码审核缺少有效的固定来源")
	}
	if p.Waiting == nil {
		p.Waiting = map[string]any{}
	}
	out := p.Waiting
	out["decision"], out["actorId"], out["decidedAt"], out["expiresAt"] = p.Decision, p.ActorID, p.Now, p.ExpiresAt
	result := GateResult{Status: "FAILED", Summary: "管理员已拒绝。", Output: out}
	if p.Decision == "APPROVE" {
		result.Status, result.Summary = "SUCCESS", "管理员已批准。"
		if p.NodeType == "SOURCE_REVIEW" {
			result.Summary = "管理员已审核通过。"
			out["review"] = map[string]any{"runId": p.RunID, "nodeId": p.NodeID, "actorId": p.ActorID, "hash": recorded}
		}
	}
	return result, nil
}
