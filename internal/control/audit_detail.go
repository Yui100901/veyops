package control

import "strings"

// Only identifiers and change metadata belong in audit detail. Apply the same
// field policy to historic records on read and to new records before storage.
func auditDetail(v any) any {
	switch value := v.(type) {
	case map[string]any:
		out := make(object, len(value))
		for k, item := range value {
			key := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(k))
			switch key {
			case "password", "currentpassword", "oldpassword", "newpassword", "passwordhash", "token", "accesstoken", "refreshtoken", "apikey", "apisecret", "secret", "privatekey", "passphrase", "authorization", "cookie", "ciphertext", "authtag", "nonce", "credentialnonce", "plaintext":
				out[k] = "[REDACTED]"
			default:
				out[k] = auditDetail(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = auditDetail(item)
		}
		return out
	default:
		return value
	}
}
