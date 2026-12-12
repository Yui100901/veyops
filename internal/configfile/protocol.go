// Package configfile defines the private stdin/stdout protocol of the on-host
// file helper. Its contents and responses must never flow into the task log.
package configfile

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

//go:embed agent.py
var helper string
var Command = "exec python3 -I -S -c '" + strings.ReplaceAll(helper, "'", `'"'"'`) + "'"

type Reading struct {
	State  string  `json:"state"`
	Digest *string `json:"digest"`
	Token  string  `json:"token"`
}
type Request struct {
	Action     string   `json:"action"`
	Path       string   `json:"path"`
	Operation  string   `json:"operationId"`
	Content    *string  `json:"content,omitempty"`
	Create     bool     `json:"create"`
	Validation string   `json:"validation,omitempty"`
	Expected   *Reading `json:"expected,omitempty"`
}
type Reply struct {
	Status string  `json:"status"`
	Digest *string `json:"digest"`
}
type Exchange func(context.Context, []byte) ([]byte, error)

func ValidPath(s string) bool {
	if len(s) < 2 || len(s) > 4096 || s[0] != '/' || path.Clean(s) != s || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return false
	}
	parts := strings.Split(s[1:], "/")
	return !slices.Contains([]string{"dev", "proc", "sys"}, parts[0]) && !slices.Contains(parts, ".veyops-config-state")
}
func digest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func ExchangeFile(ctx context.Context, in Request, exchange Exchange) Reply {
	if _, e := uuid.Parse(in.Operation); e != nil || !ValidPath(in.Path) {
		return Reply{Status: "CONFLICT"}
	}
	success := "RESTORED"
	switch in.Action {
	case "apply":
		success = "APPLIED"
		r := in.Expected
		if r == nil || !digest(r.Token) || !(r.State == "PRESENT" && r.Digest != nil && digest(*r.Digest) || r.State == "MISSING" && r.Digest == nil && in.Create) {
			return Reply{Status: "CONFLICT"}
		}
		if !slices.Contains([]string{"NONE", "JSON", "INI"}, in.Validation) || in.Content == nil || len(*in.Content) > 256<<10 || !utf8.ValidString(*in.Content) || strings.ContainsRune(*in.Content, 0) {
			return Reply{Status: "VALIDATION_FAILED"}
		}
	case "restore":
	default:
		return Reply{Status: "FAILED"}
	}
	body, e := json.Marshal(in)
	if e != nil {
		return Reply{Status: "FAILED"}
	}
	raw, e := exchange(ctx, append(body, '\n'))
	var reply Reply
	if e != nil || len(raw) > 4096 || json.Unmarshal(raw, &reply) != nil {
		return Reply{Status: "UNKNOWN"}
	}
	if reply.Status == success && (reply.Digest != nil && digest(*reply.Digest) || success == "RESTORED" && reply.Digest == nil) {
		return reply
	}
	if slices.Contains([]string{"CONFLICT", "VALIDATION_FAILED", "FAILED"}, reply.Status) {
		return Reply{Status: reply.Status}
	}
	return Reply{Status: "UNKNOWN"}
}
