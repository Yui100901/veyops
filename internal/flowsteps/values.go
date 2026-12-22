package flowsteps

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The event allowlist is independent of arbitrary webhook JSON. Providers
// project the verified event envelope onto these keys before scheduling.
var EventFields = map[string]string{
	"kind": "TEXT", "eventSource": "TEXT", "eventId": "TEXT", "triggeredAt": "NUMBER", "upstreamStatus": "TEXT", "upstreamRunId": "TEXT", "ref": "TEXT", "commitSha": "TEXT",
	"sourceKind": "TEXT", "capabilityId": "TEXT", "capabilityVersion": "NUMBER", "traceId": "TEXT", "causeId": "TEXT", "level": "TEXT", "depth": "NUMBER", "typeVersion": "NUMBER", "occurredAt": "NUMBER",
	"resourceId": "TEXT", "eventType": "TEXT", "quality": "TEXT", "number": "NUMBER", "text": "TEXT", "boolean": "BOOLEAN",
}
var Qualities = []string{"GOOD", "MISSING", "STALE", "FAILED", "SKIPPED", "UNKNOWN"}
var secretName = regexp.MustCompile(`(?i)(password|passwd|secret|token|credential|api[_-]?key|private[_-]?key|authorization)`)
var assignment = regexp.MustCompile(`(?i)(?:password|passwd|secret|token|credential|api[_-]?key|private[_-]?key|authorization)[\s\p{Z}]*[:=]\s*\S+|(?:^|\s)bearer\s+\S+|-----BEGIN [A-Z ]*PRIVATE KEY-----`)

func PublicKey(key string) bool {
	return validField.MatchString(key) && !slices.Contains([]string{"constructor", "prototype", "__proto__", "artifactIds", "sources", "release", "taskId", "branchId", "inputs", "evidence"}, key) && !secretName.MatchString(key)
}
func Sensitive(v any) bool { s, ok := v.(string); return ok && assignment.MatchString(s) }

func FieldByKey(fields []Field, key string) (Field, bool) {
	for _, f := range fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}
func Literal(kind, raw string) (any, bool) {
	switch kind {
	case "TEXT":
		return raw, !Sensitive(raw) && Scalar(kind, raw)
	case "NUMBER":
		v, err := strconv.ParseFloat(raw, 64)
		return v, err == nil && Scalar(kind, v) && !strings.ContainsAny(raw, "xXpP_")
	case "BOOLEAN":
		return raw == "true", raw == "true" || raw == "false"
	}
	return nil, false
}
func init() {
	// A scalar can be supplied as a literal or bound to an upstream field.
	for _, kind := range []string{"NUMBER", "TEXT", "BOOLEAN"} {
		f := Field{Key: "value", Type: kind, Label: "值"}
		label := map[string]string{"NUMBER": "数值", "TEXT": "文本", "BOOLEAN": "布尔值"}[kind]
		RegisterPure(Descriptor{Provider: "flows", Type: kind + "_VALUE", Label: label, Version: 1, Inputs: []Field{f}, Outputs: []Field{f, {Key: "quality", Label: "数据质量", Type: "TEXT", Required: true}}}, func(settings Object) (Object, error) {
			if v, ok := settings["value"]; ok {
				return Object{"value": v, "quality": "GOOD"}, nil
			}
			return Object{"quality": "MISSING"}, nil
		})
	}
}
