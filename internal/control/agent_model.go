package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

type agentPrompt struct {
	endpoint, model, key string
	messages, tools      []object
	redactions           []string
	deadline             time.Time // Shared with a continuation on the same provider.
	requireTool          bool
	grant                func(context.Context) (string, error)
	verify               func(context.Context) error
}

var errAgentOutputLimit = reject(502, "模型答复达到输出上限，请精简要求或分步生成")

const agentWireLimit = 2 << 20

type agentToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type agentReply struct {
	Text  string          `json:"content"`
	Calls []agentToolCall `json:"tool_calls,omitempty"`
}

// The optional model process formats the request and result. Only Go holds
// the provider URL, Authorization header and reusable credential.
func callAgentModel(ctx context.Context, p agentPrompt) (agentReply, error) {
	var empty agentReply
	endpoint, model, key := p.endpoint, p.model, p.key
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" {
		return empty, reject(503, "AI 助手已停用")
	}
	script := os.Getenv("VEYOPS_AI_AGENT_ENTRY")
	if script == "" {
		script = filepath.Join("apps", "agent", "dist", "worker.js")
	}
	cmd := exec.CommandContext(ctx, "node", script, "--stdio")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if root := os.Getenv("SystemRoot"); root != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+root)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return empty, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return empty, err
	}
	if err = cmd.Start(); err != nil {
		return empty, reject(503, "AI 模型进程不可用")
	}
	defer func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	const limit = agentWireLimit
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), limit+65536)
	token := uuid.NewString()
	if p.grant != nil {
		token, err = p.grant(ctx)
		if err != nil {
			return empty, err
		}
	}
	exchange := func(req object, expected string) (object, error) {
		req["version"] = 2
		req["token"] = token
		if err := json.NewEncoder(in).Encode(req); err != nil || !scanner.Scan() {
			return nil, reject(503, "AI 模型进程中断或超时")
		}
		var r object
		if json.Unmarshal(scanner.Bytes(), &r) != nil || r["token"] != token || r["version"] != float64(2) || r["type"] != expected {
			return nil, reject(502, "AI 模型回执无效")
		}
		return r, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return empty, reject(400, "模型地址无效")
	}
	host := ""
	if strings.EqualFold(u.Hostname(), "api.deepseek.com") {
		host = "api.deepseek.com"
	}
	reply, err := exchange(object{"type": "invoke", "options": object{"providerHost": host, "hasTools": len(p.tools) > 0, "requireTool": p.requireTool}}, "request")
	if err != nil {
		return empty, err
	}
	options, ok := reply["options"].(map[string]any)
	if !ok {
		return empty, reject(502, "AI 模型选项无效")
	}
	// Let the provider allocate its context between input, reasoning and output.
	body := object{"model": model, "messages": p.messages, "stream": false}
	if len(p.tools) > 0 {
		body["tools"] = p.tools
	}
	for k, v := range options {
		valid := false
		switch k {
		case "thinking":
			opt := obj(v)
			valid = len(opt) == 1 && opt["type"] == "disabled"
		case "tool_choice":
			valid = len(p.tools) > 0 && (v == "auto" && !p.requireTool || v == "required" && p.requireTool)
		case "parallel_tool_calls":
			valid = p.requireTool && v == false
		}
		if !valid {
			return empty, reject(502, "AI 模型选项无效")
		}
		body[k] = v
	}
	if p.requireTool && (body["tool_choice"] != "required" || body["parallel_tool_calls"] != false) {
		return empty, reject(502, "AI 工具选项无效")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return empty, err
	}
	if len(data) > limit {
		return empty, reject(400, "对话上下文过大，请新建会话或减少关注资源")
	}
	if p.verify != nil {
		if err = p.verify(ctx); err != nil {
			return empty, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return empty, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return empty, modelTransportError(ctx)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
		return empty, modelHTTPError(res.StatusCode, detail)
	}
	data, err = io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return empty, modelTransportError(ctx)
	}
	if len(data) > limit {
		return empty, reject(502, "AI 服务响应无效或过大")
	}
	var response struct {
		Error   json.RawMessage
		Choices []struct {
			Message      object
			FinishReason string `json:"finish_reason"`
		}
	}
	if json.Unmarshal(data, &response) != nil {
		return empty, unavailableModel("invalid_response", "AI 服务响应格式无效")
	}
	if len(response.Choices) > 0 {
		first := response.Choices[0]
		if first.FinishReason == "content_filter" || first.FinishReason == "safety" || field(first.Message, "refusal") != "" {
			return empty, reject(502, "模型拒绝了当前请求")
		}
	}
	if len(response.Error) > 0 && string(response.Error) != "null" {
		return empty, modelHTTPError(res.StatusCode, data)
	}
	if len(response.Choices) == 0 {
		return empty, unavailableModel("invalid_response", "AI 服务响应格式无效")
	}
	choice := response.Choices[0]
	// Discard the entire tool sequence, even a syntactically complete call
	// preceding a truncated sibling. Only plain chat text can be continued.
	truncated := choice.FinishReason == "length"
	if truncated && (p.requireTool || !plainAgentText(choice.Message)) {
		return empty, errAgentOutputLimit
	}
	if choice.Message == nil {
		return empty, reject(502, "AI 服务响应格式无效")
	}
	if len(p.redactions) == 0 {
		p.redactions = []string{key}
	}
	candidate, err := modelCandidate(choice.Message, p.redactions, len(p.tools) > 0)
	if err != nil {
		return empty, err
	}
	reply, err = exchange(object{"type": "response", "candidate": candidate}, "result")
	if err != nil {
		return empty, err
	}
	var result agentReply
	if json.Unmarshal([]byte(encode(reply["message"])), &result) != nil || encode(result) != encode(candidate) {
		return empty, reject(502, "AI 模型回执无效")
	}
	if truncated {
		return result, errAgentOutputLimit
	}
	return result, nil
}

func plainAgentText(msg object) bool {
	if msg["function_call"] != nil || strings.TrimSpace(field(msg, "content")) == "" {
		return false
	}
	calls, ok := msg["tool_calls"].([]any)
	return msg["tool_calls"] == nil || ok && len(calls) == 0
}

// Reject malformed values before IPC, including unexpected nested objects in
// provider fields. The adapter cannot replace a call with a different request.
func modelCandidate(raw object, keys []string, hasTools bool) (agentReply, error) {
	var candidate agentReply
	invalid := reject(502, "AI 模型响应格式无效")
	if raw["content"] == nil && raw["tool_calls"] == nil {
		return candidate, invalid
	}
	if json.Unmarshal([]byte(encode(selectFields(raw, "content", "tool_calls"))), &candidate) != nil || len(candidate.Calls) > 8 || len(candidate.Calls) > 0 && !hasTools {
		return agentReply{}, invalid
	}
	candidate.Text = redactModelText(candidate.Text, keys...)
	for _, c := range candidate.Calls {
		if !validText(c.ID, 1, 512) || c.Type != "function" || !validText(c.Function.Name, 1, 128) || len(c.Function.Arguments) > 65536 ||
			redactModelText(c.ID, keys...) != c.ID || redactModelText(c.Function.Name, keys...) != c.Function.Name || sensitiveToolArguments(c.Function.Arguments, keys...) {
			return agentReply{}, reject(502, "AI 工具调用无效")
		}
	}
	return candidate, nil
}

func sensitiveToolArguments(args string, keys ...string) bool {
	var data object
	if json.Unmarshal([]byte(args), &data) != nil || data == nil {
		return true
	}
	canonical := encode(data)
	for _, key := range keys {
		if key != "" && (strings.Contains(args, key) || strings.Contains(canonical, key)) {
			return true
		}
	}
	return encodedModelData(data, keys...) != canonical
}
