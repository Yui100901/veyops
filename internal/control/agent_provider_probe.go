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

func redactModelText(s string, keys ...string) string {
	// Match only original text. Do not expand the replacement itself when
	// several models share a key or a local placeholder matches part of it.
	var pairs []string
	for _, key := range keys {
		if key != "" && strings.Contains(s, key) {
			pairs = append(pairs, key, "[REDACTED]")
		}
	}
	if len(pairs) > 0 {
		s = strings.NewReplacer(pairs...).Replace(s)
	}
	return aiURLSecret.ReplaceAllString(aiNamedSecret.ReplaceAllString(aiKeyText.ReplaceAllString(s, "[REDACTED]"), "${1}[REDACTED]"), "${1}[REDACTED]@")
}

type probeBinding struct {
	base, model                    string
	timeout, enabled               int
	credential, cipher, nonce, tag sql.NullString
}

func (q *request) providerProbeBinding(id string) (b probeBinding, err error) {
	err = q.row(`select p.base_url,p.model,p.timeout_seconds,p.enabled,c.id,c.ciphertext,c.nonce,c.auth_tag from ai_providers p left join credentials c on c.id=p.credential_id and c.type='API_KEY' and c.status='ACTIVE' where p.id=?`, id).Scan(&b.base, &b.model, &b.timeout, &b.enabled, &b.credential, &b.cipher, &b.nonce, &b.tag)
	return
}

// Starting the Agent can outlive the authorizing session or the selected key.
// Revalidate at dispatch and before returning a provider response to the UI.
func (q *request) verifyProbeBinding(ctx context.Context, id string, expected probeBinding) error {
	check := *q
	check.Request = check.Request.WithContext(ctx)
	if err := check.authorize(admin, false); err != nil {
		return err
	}
	current, err := check.providerProbeBinding(id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || check.user.ID != q.user.ID || current != expected || !current.credential.Valid {
		return reject(409, "供应商或凭据已变更，请重新测试")
	}
	return nil
}

func (q *request) probeProvider() (any, error) {
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" {
		return nil, reject(503, "AI 助手已停用")
	}
	id := chi.URLParam(q.Request, "id")
	binding, err := q.providerProbeBinding(id)
	base, model, timeout := binding.base, binding.model, binding.timeout
	cipher, nonce, tag := binding.cipher, binding.nonce, binding.tag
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
	verify := func(ctx context.Context) error { return q.verifyProbeBinding(ctx, id, binding) }
	text, err := probeModel(ctx, endpoint, model, keys["apiKey"], verify)
	if err != nil {
		return nil, err
	}
	if err = verify(ctx); err != nil {
		return nil, err
	}
	if err = q.audit("ai.provider.test", "ai_provider", id, nil); err != nil {
		return nil, err
	}
	runes := []rune(text)
	return object{"success": true, "model": model, "message": string(runes[:min(len(runes), 300)])}, nil
}

func probeModel(ctx context.Context, endpoint, model, key string, verify func(context.Context) error) (string, error) {
	reply, err := callAgentModel(ctx, agentPrompt{
		endpoint: endpoint, model: model, key: key, verify: verify,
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
