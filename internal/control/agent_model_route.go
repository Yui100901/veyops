package control

import (
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
)

// Resolve only explicitly selected providers. Keep the entire ordered snapshot
// immutable: a later fallback must not send this turn to a newly added endpoint.
func (q *request) modelConnections() ([]chatConnection, error) {
	if os.Getenv("VEYOPS_AI_AGENT_ENABLED") == "false" || q.api.Vault == nil {
		return nil, reject(503, "AI 助手已停用")
	}
	// A single statement keeps priority, endpoints and credentials coherent
	// even inside a PostgreSQL READ COMMITTED worker transaction.
	rows, err := q.rows(`select p.id,p.enabled,s.value_json,p.base_url,p.model,p.timeout_seconds,
		c.id as credential,c.ciphertext,c.nonce,c.auth_tag from ai_providers p
		left join system_settings s on p.enabled=1 and s.key=?
		left join credentials c on c.id=p.credential_id and c.type='API_KEY' and c.status='ACTIVE'`, providerOrderKey)
	if err != nil {
		return nil, err
	}
	order := providerOrderFromRows(rows)
	if len(order) == 0 {
		return nil, reject(503, "请先配置并启用 AI Provider")
	}
	available := make(map[string]chatConnection, len(rows))
	for _, row := range rows {
		endpoint, err := providerURL(field(row, "base_url"))
		timeout, _ := row["timeout_seconds"].(int64)
		if err != nil || row["credential"] == nil || timeout < 5 || timeout > 180 || field(row, "model") == "" {
			continue
		}
		id := field(row, "id")
		available[id] = chatConnection{
			ID: id, Endpoint: endpoint, Model: field(row, "model"), Timeout: int(timeout),
			Credential: field(row, "credential"),
			Envelope:   secrets.Envelope{Ciphertext: field(row, "ciphertext"), Nonce: field(row, "nonce"), Tag: field(row, "auth_tag")},
		}
	}
	var conns []chatConnection
	for _, id := range order {
		if c, ok := available[id]; ok {
			conns = append(conns, c)
		}
	}
	if len(conns) == 0 {
		return nil, reject(503, "没有可用的 AI 模型连接，请检查配置及凭据")
	}
	return conns, nil
}

type modelTarget struct {
	chatConnection
	key string
}

type modelRoute struct {
	connections []chatConnection
	targets     []modelTarget
	redactions  []string
	current     int
}

func openModelRoute(vault *secrets.Vault, connections []chatConnection) (modelRoute, error) {
	route := modelRoute{connections: connections}
	for _, c := range connections {
		cred, err := vault.Open(c.Envelope)
		if err != nil || strings.TrimSpace(cred["apiKey"]) == "" {
			continue
		}
		key := cred["apiKey"]
		route.targets = append(route.targets, modelTarget{chatConnection: c, key: key})
		if !slices.Contains(route.redactions, key) {
			route.redactions = append(route.redactions, key)
		}
	}
	if len(route.redactions) == 0 {
		return modelRoute{}, reject(400, "AI Provider 凭据不可用")
	}
	// Redact a longer key before a key which happens to be its prefix.
	slices.SortFunc(route.redactions, func(a, b string) int { return len(b) - len(a) })
	return route, nil
}

// Only failures at the upstream HTTP boundary may advance the cursor. Local
// authorization, IPC, output validation and tool execution are never retried.
type modelOutage struct {
	reason string
	error
}

func (e *modelOutage) Unwrap() error { return e.error }

func unavailableModel(reason, message string) error {
	return &modelOutage{reason: reason, error: reject(502, message)}
}

// A cursor belongs to one turn (or one diagnosis). The caller keeps its
// original tool receipts and only the unfulfilled completion is resubmitted.
func (r *modelRoute) invoke(q *request, prompt *agentPrompt) (agentReply, error) {
	ctx := q.Context()
	for r.current < len(r.targets) {
		if err := ctx.Err(); err != nil {
			return agentReply{}, err
		}
		i := r.current
		c := r.targets[i]
		prompt.endpoint, prompt.model, prompt.key = c.Endpoint, c.Model, c.key
		prompt.redactions = r.redactions
		budget := time.Duration(c.Timeout) * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			// Share the remaining parent budget, especially the shorter
			// diagnosis deadline. Unused time remains for later providers.
			budget = min(budget, time.Until(deadline)/time.Duration(len(r.targets)-i))
		}
		if prompt.deadline.IsZero() {
			prompt.deadline = time.Now().Add(budget)
		}
		call, cancel := context.WithDeadline(ctx, prompt.deadline)
		reply, err := callAgentModel(call, *prompt)
		cancel()
		var outage *modelOutage
		if !errors.As(err, &outage) || ctx.Err() != nil {
			return reply, err
		}
		prompt.deadline = time.Time{}
		r.current++
		if r.current == len(r.targets) {
			if i == 0 {
				return agentReply{}, err
			}
			return agentReply{}, reject(502, "已按优先级尝试所有可用模型，均未成功，请检查额度、服务状态和网络")
		}
		// Avoid logging the URL, raw response, conversation or credential.
		next := r.targets[r.current].ID
		if err := q.audit("ai.provider.failover", "ai_provider", c.ID, object{"reason": outage.reason, "nextProviderId": next}); err != nil {
			log.Print("AI provider failover audit unavailable")
		}
	}
	return agentReply{}, reject(503, "没有可用的 AI 模型连接")
}
