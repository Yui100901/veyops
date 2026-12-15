package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
)

const (
	providerSelectionLock = "ai:provider-selection-lock"
	providerOrderKey      = "ai:provider-order"
)

// Keep the single physical primary readable by older binaries. A list saved
// under a different primary must never activate otherwise disabled providers.
type providerFallbacks struct {
	PrimaryID   string   `json:"primaryId"`
	FallbackIDs []string `json:"fallbackIds"`
}

// Read the selection in a single statement, including outside transactions.
// Credential validity is a dispatch-time decision. A disabled credential must
// not silently remove a provider from the administrator's expected order.
func (q *request) providerOrder() ([]string, error) {
	rows, err := q.rows(`select p.id,p.enabled,s.value_json
		from ai_providers p left join system_settings s on p.enabled=1 and s.key=?`, providerOrderKey)
	if err != nil {
		return nil, err
	}
	return providerOrderFromRows(rows), nil
}

func providerOrderFromRows(rows []object) []string {
	var primary, raw string
	available := make(map[string]bool, len(rows))
	for _, row := range rows {
		id := field(row, "id")
		if row["enabled"] == int64(1) {
			primary, raw = id, field(row, "value_json")
		} else {
			available[id] = true
		}
	}
	if primary == "" {
		return []string{}
	}
	order := []string{primary}
	var saved providerFallbacks
	if raw != "" && json.Unmarshal([]byte(raw), &saved) == nil && saved.PrimaryID == primary {
		for _, id := range saved.FallbackIDs {
			if available[id] {
				order = append(order, id)
				delete(available, id)
			}
		}
	}
	return order
}

// Writers hold providerSelectionLock in the same transaction as the provider
// edit and its audit record. Release the unique primary slot before promotion.
func (q *request) storeProviderOrder(before, after []string) error {
	if slices.Equal(before, after) {
		return nil
	}
	if len(before) == 0 || len(after) == 0 || before[0] != after[0] {
		if _, err := q.exec("update ai_providers set enabled=0 where enabled=1"); err != nil {
			return err
		}
		if len(after) > 0 {
			var id string
			if err := q.row("update ai_providers set enabled=1 where id=? returning id", after[0]).Scan(&id); err != nil {
				return err
			}
		}
	}
	if len(after) < 2 {
		_, err := q.exec("delete from system_settings where key=?", providerOrderKey)
		return err
	}
	saved := providerFallbacks{PrimaryID: after[0], FallbackIDs: after[1:]}
	_, err := q.exec(`insert into system_settings(key,value_json,updated_at) values(?,?,?)
		on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at`, providerOrderKey, encode(saved), now())
	return err
}

func (q *request) setProviderEnabled(order []string, id string, enabled bool) ([]string, error) {
	i := slices.Index(order, id)
	if (i >= 0) == enabled {
		return order, nil
	}
	var next []string
	if enabled {
		next = append(order, id)
	} else {
		next = slices.Delete(slices.Clone(order), i, i+1)
	}
	return next, q.storeProviderOrder(order, next)
}

func orderedProviderIDs(v any) ([]string, error) {
	ids, ok := v.([]any)
	if !ok {
		return nil, reject(400, "providerIds 和 expectedOrder 必须是模型 ID 数组")
	}
	out := make([]string, len(ids))
	seen := make(map[string]bool, len(ids))
	for i, raw := range ids {
		id, ok := raw.(string)
		if !ok || id == "" || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || seen[id] {
			return nil, reject(400, "模型 ID 无效或重复")
		}
		seen[id] = true
		out[i] = id
	}
	return out, nil
}

// A broken or revoked key must not prevent removing a provider. Only newly
// enabled providers and newly bound credentials need an active, readable key.
func (q *request) requireProviderKey(id any) error {
	query := `select ciphertext,nonce,auth_tag from credentials where id=? and type='API_KEY' and status='ACTIVE'`
	if q.api.Database.Dialect == "postgres" {
		query += " for share"
	}
	var key secrets.Envelope
	err := q.row(query, id).Scan(&key.Ciphertext, &key.Nonce, &key.Tag)
	if errors.Is(err, sql.ErrNoRows) {
		return reject(400, "请选择启用的 API_KEY 凭据")
	}
	if err != nil {
		return err
	}
	if q.api.Vault == nil {
		return reject(503, "凭据服务不可用")
	}
	values, err := q.api.Vault.Open(key)
	if err != nil || strings.TrimSpace(values["apiKey"]) == "" {
		return reject(400, "AI Provider 凭据不可用")
	}
	return nil
}

func (q *request) listProviders() (any, error) {
	order, err := q.providerOrder()
	if err != nil {
		return nil, err
	}
	return q.providerRows("", order)
}

func (q *request) saveProviderOrder() (any, error) {
	body, err := q.body("providerIds", "expectedOrder")
	if err != nil {
		return nil, err
	}
	next, err := orderedProviderIDs(body["providerIds"])
	if err != nil {
		return nil, err
	}
	expected, err := orderedProviderIDs(body["expectedOrder"])
	if err != nil {
		return nil, err
	}
	if err = q.lock(providerSelectionLock); err != nil {
		return nil, err
	}
	current, err := q.providerOrder()
	if err != nil {
		return nil, err
	}
	if !slices.Equal(expected, current) {
		return nil, reject(409, "模型启用顺序已变化，请刷新后重试")
	}
	rows, err := q.providerRows("", current)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]object, len(rows))
	for _, row := range rows {
		byID[field(row, "id")] = row
	}
	for _, id := range next {
		r := byID[id]
		if r == nil {
			return nil, reject(400, "模型不存在，请刷新后重试")
		}
		if r["enabled"] == true {
			continue
		}
		if _, err := providerURL(field(r, "baseUrl")); err != nil {
			return nil, reject(400, "AI Base URL 无效或未获准使用 HTTP")
		}
		if err = q.requireProviderKey(r["credentialId"]); err != nil {
			return nil, err
		}
	}
	if err = q.storeProviderOrder(current, next); err != nil {
		return nil, err
	}
	if err = q.audit("ai.provider.order", "ai_provider", nil, object{"previousProviderIds": current, "providerIds": next}); err != nil {
		return nil, err
	}
	return q.providerRows("", next)
}
