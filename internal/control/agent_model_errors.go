package control

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

func modelTransportError(ctx context.Context) error {
	reason := "network"
	if ctx.Err() == context.DeadlineExceeded {
		reason = "timeout"
	}
	return unavailableModel(reason, "AI 服务连接失败或超时")
}

// Provider error bodies are untrusted. Inspect only bounded error metadata,
// never reflect the provider's message in a response, prompt or audit record.
func modelHTTPError(status int, data []byte) error {
	const message = "AI 服务请求失败，请检查模型、额度及配置"
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(data, &envelope)
	ok := status >= 200 && status < 300
	if ok && (len(envelope.Error) == 0 || string(envelope.Error) == "null") {
		return nil
	}
	var detail struct {
		Code    string
		Type    string
		Message string
	}
	_ = json.Unmarshal(envelope.Error, &detail)
	if detail.Message == "" {
		_ = json.Unmarshal(envelope.Error, &detail.Message)
	}
	codes := []string{strings.ToLower(detail.Code), strings.ToLower(detail.Type)}
	for _, s := range codes {
		switch s {
		case "context_length_exceeded", "content_filter", "content_policy_violation", "policy_violation", "safety_violation":
			return reject(502, message)
		}
	}
	for _, s := range codes {
		switch s {
		case "insufficient_quota", "quota_exceeded", "insufficient_balance", "balance_insufficient", "billing_hard_limit_reached", "credits_exhausted":
			return unavailableModel("quota", message)
		case "rate_limit_exceeded", "rate_limit_error", "too_many_requests":
			return unavailableModel("rate_limit", message)
		case "model_not_found", "model_unavailable", "invalid_api_key", "authentication_error":
			return unavailableModel("configuration", message)
		case "server_error", "overloaded_error", "service_unavailable":
			return unavailableModel("upstream", message)
		}
	}
	// Some providers use a broad invalid_request_error type even for
	// payment and authentication failures. Trust the specific HTTP status
	// before falling back to message matching for generic responses.
	switch status {
	case http.StatusUnauthorized, http.StatusNotFound:
		return unavailableModel("configuration", message)
	case http.StatusPaymentRequired:
		return unavailableModel("quota", message)
	case http.StatusRequestTimeout:
		return unavailableModel("timeout", message)
	case http.StatusTooManyRequests:
		return unavailableModel("rate_limit", message)
	}
	if status >= 500 && status < 600 {
		return unavailableModel("upstream", message)
	}
	for _, s := range codes {
		switch s {
		case "invalid_request_error", "invalid_request", "invalid_parameter", "invalid_prompt":
			return reject(502, message)
		}
	}
	diagnostic := strings.ToLower(detail.Message)
	for _, phrase := range []string{"insufficient quota", "insufficient balance", "insufficient credits", "exceeded your current quota", "余额不足", "额度不足", "配额耗尽"} {
		if strings.Contains(diagnostic, phrase) {
			return unavailableModel("quota", message)
		}
	}
	return reject(502, message)
}
