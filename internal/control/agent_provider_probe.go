package control

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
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

func probeModel(ctx context.Context, endpoint, model, key string) (string, error) {
	reply, err := callAgentModel(ctx, agentPrompt{
		endpoint: endpoint, model: model, key: key,
		messages: []object{{"role": "user", "content": "Reply with OK only."}},
	})
	if err != nil {
		return "", err
	}
	if reply.Text == "" {
		return "", reject(404, "模型未返回文本，请检查模型配置")
	}
	return reply.Text, nil
}
