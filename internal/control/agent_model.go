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

	"github.com/google/uuid"
)

type agentPrompt struct {
	endpoint, model, key string
	messages, tools      []object
	requireTool          bool
	grant                func(context.Context) (string, error)
	verify               func(context.Context) error
}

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
	const limit = 2 << 20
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
	u, _ := url.Parse(endpoint)
	reply, err := exchange(object{"type": "invoke", "options": object{"providerHost": u.Hostname(), "hasTools": len(p.tools) > 0, "requireTool": p.requireTool}}, "request")
	if err != nil {
		return empty, err
	}
	options, ok := reply["options"].(map[string]any)
	if !ok {
		return empty, reject(502, "AI 模型选项无效")
	}
	body := object{"model": model, "messages": p.messages, "stream": false, "max_tokens": 4096}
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
		return empty, reject(502, "AI 服务连接失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return empty, reject(502, "AI 服务请求失败，请检查模型、额度及配置")
	}
	data, err = io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return empty, reject(502, "AI 服务响应无效或过大")
	}
	var response struct{ Choices []struct{ Message object } }
	if json.Unmarshal(data, &response) != nil || len(response.Choices) == 0 || response.Choices[0].Message == nil {
		return empty, reject(502, "AI 服务响应格式无效")
	}
	raw := response.Choices[0].Message
	candidate := selectFields(raw, "content", "tool_calls")
	if content, ok := candidate["content"].(string); ok {
		candidate["content"] = redactModelText(content, key)
	}
	// Keep credentials, reasoning, and unrecognized provider fields out of the child process.
	if _, has := candidate["tool_calls"]; has {
		calls, ok := candidate["tool_calls"].([]any)
		if !ok || len(calls) > 8 || len(calls) > 0 && len(p.tools) == 0 {
			return empty, reject(502, "AI 工具调用无效")
		}
		for i, row := range calls {
			c := obj(row)
			call := selectFields(c, "id", "type")
			call["function"] = selectFields(obj(c["function"]), "name", "arguments")
			f := obj(call["function"])
			if strings.Contains(field(call, "id"), key) || strings.Contains(field(f, "name"), key) || sensitiveToolArguments(field(f, "arguments"), key) {
				return empty, reject(502, "AI 工具调用包含敏感信息")
			}
			calls[i] = call
		}
	}
	reply, err = exchange(object{"type": "response", "candidate": candidate}, "result")
	if err != nil {
		return empty, err
	}
	var result agentReply
	if json.Unmarshal([]byte(encode(reply["message"])), &result) != nil || len(result.Calls) > 8 || len(result.Calls) > 0 && len(p.tools) == 0 {
		return empty, reject(502, "AI 模型回执无效")
	}
	for _, c := range result.Calls {
		if !validText(c.ID, 1, 512) || c.Type != "function" || !validText(c.Function.Name, 1, 128) || len(c.Function.Arguments) > 65536 || strings.Contains(c.ID, key) || strings.Contains(c.Function.Name, key) || sensitiveToolArguments(c.Function.Arguments, key) {
			return empty, reject(502, "AI 工具调用无效")
		}
	}
	result.Text = redactModelText(result.Text, key)
	return result, nil
}

func sensitiveToolArguments(args, key string) bool {
	if strings.Contains(args, key) {
		return true
	}
	var data object
	if json.Unmarshal([]byte(args), &data) != nil || data == nil {
		return true
	}
	return encodedModelData(data, key) != encode(data)
}
