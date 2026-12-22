// Package logextract implements a single bounded RE2 match and optional
// scalar conversion. There is no template expansion, eval, I/O or scripting.
package logextract

import (
	"errors"
	"math"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxBytes = 8192
const MatchBudget = 20 * time.Millisecond
const MaxWork = 800000

type Matcher struct {
	re   *regexp.Regexp
	kind string
	cost int
}
type Result struct {
	Status string `json:"status"`
	Value  any    `json:"value,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func Compile(pattern, kind string) (*Matcher, error) {
	if len(pattern) == 0 || len(pattern) > 256 || !utf8.ValidString(pattern) || strings.ContainsAny(pattern, "\x00\r\n") {
		return nil, errors.New("匹配表达式需要 1–256 字节单行 RE2 模式")
	}
	expr, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, errors.New("请输入有效 RE2 模式，不支持回溯引用或脚本")
	}
	program, e := syntax.Compile(expr.Simplify())
	if e != nil || len(program.Inst) > 256 {
		return nil, errors.New("表达式过于复杂")
	}
	re, e := regexp.Compile(pattern)
	if e != nil || re.MatchString("") {
		return nil, errors.New("表达式不可匹配空串")
	}
	switch kind {
	case "":
		if re.NumSubexp() != 0 {
			return nil, errors.New("仅匹配事件时不能使用捕获组")
		}
	case "boolean", "text", "enum", "integer", "number":
		if re.NumSubexp() != 1 {
			return nil, errors.New("请用一对括号捕获一个值")
		}
	default:
		return nil, errors.New("不支持这种输出类型")
	}
	return &Matcher{re, kind, len(program.Inst)}, nil
}
func (m *Matcher) Match(line string, deadline time.Time) Result {
	if len(line) > MaxBytes {
		return Result{Status: "TOO_LONG", Reason: "单行超过 8192 字节，跳过提取"}
	}
	timeout := Result{Status: "TIMEOUT", Reason: "超出单行解析预算"}
	if time.Now().After(deadline) || m.cost*len(line) > MaxWork {
		return timeout
	}
	match := m.re.FindStringSubmatch(line)
	if time.Now().After(deadline) {
		return timeout
	}
	if len(match) == 0 {
		return Result{Status: "UNMATCHED"}
	}
	if m.kind == "" {
		return Result{Status: "MATCHED"}
	}
	raw := strings.TrimSpace(match[1])
	invalid := Result{Status: "INVALID", Reason: "捕获值为空、已脱敏、超长或类型不符"}
	if raw == "" || len(raw) > 256 || strings.Contains(raw, "[REDACTED]") {
		return invalid
	}
	var v any = raw
	switch m.kind {
	case "boolean":
		switch strings.ToLower(raw) {
		case "true", "1":
			v = true
		case "false", "0":
			v = false
		default:
			return invalid
		}
	case "number", "integer":
		if strings.ContainsAny(raw, "xX_") {
			return invalid
		}
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || m.kind == "integer" && (n != math.Trunc(n) || math.Abs(n) > 9007199254740991) {
			return invalid
		}
		v = n
	}
	return Result{Status: "MATCHED", Value: v}
}
