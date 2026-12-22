package control

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
)

var nodeKey = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$")
var nodeFieldKey = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_]{0,47}$")

type nodeField struct {
	Property string          `json:"property,omitempty"`
	Interval int             `json:"intervalSeconds,omitempty"`
	SetBy    *propertySetter `json:"setBy,omitempty"`
	Key      string          `json:"key"`
	Label    string          `json:"label"`
	Type     string          `json:"type"`
	Required bool            `json:"required,omitempty"`
	Unit     string          `json:"unit,omitempty"`
	Min      *float64        `json:"min,omitempty"`
	Max      *float64        `json:"max,omitempty"`
	Options  []string        `json:"options,omitempty"`
	Default  any             `json:"default,omitempty"`
}
type nodeLimit struct {
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	Options []string `json:"options,omitempty"`
}
type nodeCapabilityRef struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}
type nodeSummaryField struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

func nodeDecode(value any, dest any) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return reject(400, "属性格式无效")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if value == nil || dec.Decode(dest) != nil {
		return reject(400, "字段类型或属性名称无效")
	}
	return nil
}
func nodeFieldError(key, message string) error {
	return &problem{status: 400, message: message, details: object{"field": key}}
}
func validNodeKey(key string) bool {
	k := strings.ToLower(key)
	return nodeKey.MatchString(key) && k != "server" && !strings.HasPrefix(k, "server.") && k != "constructor" && k != "prototype"
}
func (f nodeField) accepts(value any) bool {
	switch f.Type {
	case "text", "credential":
		s, ok := value.(string)
		return ok && (!f.Required || strings.TrimSpace(s) != "") && validText(s, 0, 65536) && !strings.ContainsRune(s, 0)
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "number", "integer":
		n, ok := value.(float64)
		return ok && (f.Type != "integer" || n == math.Trunc(n) && math.Abs(n) <= 9007199254740991) && (f.Min == nil || n >= *f.Min) && (f.Max == nil || n <= *f.Max)
	case "enum":
		v, ok := value.(string)
		return ok && slices.Contains(f.Options, v)
	}
	return false
}
func validNodeOptions(values []string) bool {
	if len(values) == 0 || len(values) > 64 {
		return false
	}
	for i, v := range values {
		if strings.TrimSpace(v) == "" || !validText(v, 1, 100) || slices.Contains(values[:i], v) {
			return false
		}
	}
	return true
}
func validateNodeFields(fields []nodeField, property bool) error {
	if len(fields) > 64 {
		return reject(400, "最多定义 64 个字段")
	}
	keys := map[string]bool{}
	for _, f := range fields {
		if !nodeFieldKey.MatchString(f.Key) || f.Key == "constructor" || f.Key == "prototype" || keys[f.Key] || !validText(strings.TrimSpace(f.Label), 1, 80) {
			return nodeFieldError(f.Key, "字段标识重复、保留或名称无效")
		}
		if property && (f.Property != "" || f.Interval != 0 || f.SetBy != nil) {
			return nodeFieldError(f.Key, "静态接入配置不能充当观测属性")
		}
		keys[f.Key] = true
		numeric := f.Type == "number" || f.Type == "integer"
		if !validText(f.Unit, 0, 24) || !numeric && (f.Unit != "" || f.Min != nil || f.Max != nil) || f.Type != "enum" && f.Options != nil {
			return nodeFieldError(f.Key, "单位、范围或选项与字段类型冲突")
		}
		switch f.Type {
		case "number", "integer":
			if f.Min != nil && !f.accepts(*f.Min) || f.Max != nil && !f.accepts(*f.Max) {
				return nodeFieldError(f.Key, "数值范围无效")
			}
		case "enum":
			if !validNodeOptions(f.Options) {
				return nodeFieldError(f.Key, "枚举值为空或重复")
			}
		case "credential":
			if !property || f.Default != nil {
				return nodeFieldError(f.Key, "凭据只能在接入属性中引用，不能填写默认值")
			}
		case "boolean", "text":
		default:
			return nodeFieldError(f.Key, "字段类型不支持")
		}
		if f.Default != nil && !f.accepts(f.Default) {
			return nodeFieldError(f.Key, "默认值不符合约束")
		}
	}
	return nil
}

// Never expand an instance's allowed inputs beyond the published contract.
func narrowedNodeFields(fields []nodeField, limits map[string]nodeLimit) ([]nodeField, error) {
	result := slices.Clone(fields)
	used := 0
	for i, f := range fields {
		limit, ok := limits[f.Key]
		if !ok {
			continue
		}
		used++
		switch f.Type {
		case "integer", "number":
			if limit.Options != nil || limit.Min == nil && limit.Max == nil || limit.Min != nil && !f.accepts(*limit.Min) || limit.Max != nil && !f.accepts(*limit.Max) || limit.Min != nil && limit.Max != nil && *limit.Min > *limit.Max {
				return nil, nodeFieldError(f.Key, "实例只能收窄已发布的参数范围")
			}
			if limit.Min != nil {
				f.Min = limit.Min
			}
			if limit.Max != nil {
				f.Max = limit.Max
			}
		case "enum":
			if limit.Min != nil || limit.Max != nil || !validNodeOptions(limit.Options) {
				return nil, nodeFieldError(f.Key, "枚举范围无效")
			}
			for _, v := range limit.Options {
				if !slices.Contains(f.Options, v) {
					return nil, nodeFieldError(f.Key, "实例选项超出定义")
				}
			}
			f.Options = limit.Options
		default:
			return nil, nodeFieldError(f.Key, "此字段不支持收窄范围")
		}
		if f.Default != nil && !f.accepts(f.Default) {
			f.Default = nil
			f.Required = true
		}
		result[i] = f
	}
	if used != len(limits) {
		return nil, reject(400, "参数限制含有未知字段")
	}
	return result, nil
}

// Inputs may fill declared defaults. Reports and results must describe only
// what was actually observed. A missing value must never become a sample.
func nodeValues(fields []nodeField, input object, defaults bool) (object, error) {
	out := object{}
	known := map[string]bool{}
	for _, f := range fields {
		known[f.Key] = true
		value, ok := input[f.Key]
		if !ok && defaults && f.Default != nil {
			value = f.Default
			ok = true
		}
		if !ok {
			if f.Required {
				return nil, nodeFieldError(f.Key, "请填写"+f.Label)
			}
			continue
		}
		if !f.accepts(value) {
			return nil, nodeFieldError(f.Key, f.Label+" 的值不符合类型或范围")
		}
		out[f.Key] = value
	}
	for k := range input {
		if !known[k] {
			return nil, nodeFieldError(k, "包含未定义的字段")
		}
	}
	return out, nil
}

// The standard decoder accepts duplicate keys (last value wins) and nulls
// into non-nullable scalars. Configuration and confirmations must be unambiguous.
func nodeJSONValue(d *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	v, err := d.Token()
	if err != nil || v == nil {
		return false
	}
	if v != json.Delim('{') && v != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if v == json.Delim('{') {
			k, e := d.Token()
			key, ok := k.(string)
			if e != nil || !ok || seen[strings.ToLower(key)] {
				return false
			}
			seen[strings.ToLower(key)] = true
		}
		if !nodeJSONValue(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}
func (q *request) nodeBody(allowed ...string) (object, error) {
	if len(q.raw) > 0 && !nodeJSONValue(json.NewDecoder(bytes.NewReader(q.raw)), 0) {
		return nil, reject(400, "请求出现重复字段、空值或无效结构")
	}
	return q.body(allowed...)
}
