package control

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var aiKeyText = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}\b`)
var aiNamedSecret = regexp.MustCompile(`(?i)((?:api[_-]?key|password|access[_-]?token|api[_-]?secret)\s*[=:]\s*)[^\s,;"'}]+`)
var aiURLSecret = regexp.MustCompile(`(https?://)[^\s/@]+:[^\s/@]+@`)

func redactModelText(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, "[REDACTED]")
	}
	return aiURLSecret.ReplaceAllString(aiNamedSecret.ReplaceAllString(aiKeyText.ReplaceAllString(s, "[REDACTED]"), "${1}[REDACTED]"), "${1}[REDACTED]@")
}

func (q *request) probeProvider() (any, error) {
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" {
		return nil, reject(503, "AI 助手已停用")
	}
	id := chi.URLParam(q.Request, "id")
	var base, model string
	var timeout int
	var cipher, nonce, tag sql.NullString
	err := q.row(`select p.base_url,p.model,p.timeout_seconds,c.ciphertext,c.nonce,c.auth_tag from ai_providers p left join credentials c on c.id=p.credential_id and c.type='API_KEY' and c.status='ACTIVE' where p.id=?`, id).Scan(&base, &model, &timeout, &cipher, &nonce, &tag)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "AI Provider 不存在")
	}
	if err != nil {
		return nil, err
	}
	if !cipher.Valid {
		return nil, reject(400, "请选择启用的 API_KEY 凭据")
	}
	keys, err := q.api.Vault.Open(secrets.Envelope{Ciphertext: cipher.String, Nonce: nonce.String, Tag: tag.String})
	if err != nil || keys["apiKey"] == "" {
		return nil, reject(400, "AI Provider 凭据不可用")
	}
	endpoint, err := providerURL(base)
	if err != nil || timeout < 5 || timeout > 180 {
		return nil, reject(400, "AI Provider 配置无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), time.Duration(timeout)*time.Second)
	defer cancel()
	text, err := probeModel(ctx, endpoint, model, keys["apiKey"])
	if err != nil {
		return nil, err
	}
	if err = q.audit("ai.provider.test", "ai_provider", id, nil); err != nil {
		return nil, err
	}
	runes := []rune(text)
	return object{"success": true, "model": model, "message": string(runes[:min(len(runes), 300)])}, nil
}

// The optional model process formats the request and result. Only Go holds
// the provider URL, Authorization header and reusable credential.
func probeModel(ctx context.Context, endpoint, model, key string) (string, error) {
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
		return "", err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", reject(503, "AI 模型进程不可用")
	}
	defer func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	const limit = 2 << 20
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), limit+65536)
	token := uuid.NewString()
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
	reply, err := exchange(object{"type": "invoke", "options": object{"providerHost": u.Hostname(), "hasTools": false, "requireTool": false}}, "request")
	if err != nil {
		return "", err
	}
	options, ok := reply["options"].(map[string]any)
	if !ok {
		return "", reject(502, "AI 模型选项无效")
	}
	body := object{"model": model, "messages": []object{{"role": "user", "content": "Reply with OK only."}}, "stream": false, "max_tokens": 4096}
	for k, v := range options {
		thinking, ok := v.(map[string]any)
		if k != "thinking" || !ok || len(thinking) != 1 || thinking["type"] != "disabled" {
			return "", reject(502, "AI 模型选项无效")
		}
		body[k] = v
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return "", reject(502, "AI 服务连接失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", reject(502, "AI 服务请求失败，请检查模型、额度及配置")
	}
	data, err = io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return "", reject(502, "AI 服务响应无效或过大")
	}
	var response struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if json.Unmarshal(data, &response) != nil || len(response.Choices) == 0 {
		return "", reject(502, "AI 服务响应格式无效")
	}
	candidate := redactModelText(response.Choices[0].Message.Content, key)
	reply, err = exchange(object{"type": "response", "candidate": object{"content": candidate}}, "result")
	if err != nil {
		return "", err
	}
	message, _ := reply["message"].(map[string]any)
	text, _ := message["content"].(string)
	if text == "" {
		return "", reject(404, "模型未返回文本，请检查模型配置")
	}
	return redactModelText(text, key), nil
}
