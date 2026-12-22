package graphdraft

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

var inputSecret = regexp.MustCompile(`(?i)(?:token|passwd|password|secret|api[_-]?key|authorization)[[:space:]]*[:=][[:space:]]*[^[:space:]]+`)

func unsafeInput(v string) bool {
	return hasPlainCredential(v) || inputSecret.MatchString(v) || flowsteps.HasPathControl(v)
}

func reservedParameter(key string) bool {
	k := strings.ToUpper(key)
	for _, prefix := range []string{"VEYOPS_", "LD_", "DYLD_", "BASH_", "GIT_", "SSH_", "BUNDLE_", "NPM_CONFIG_"} {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return slices.Contains([]string{
		"PATH", "HOME", "IFS", "ENV", "CDPATH", "TMPDIR", "USER", "SHELL", "PWD", "OLDPWD", "SHELLOPTS", "BASHOPTS", "PS4",
		"NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "RUBYOPT", "PERL5OPT", "JAVA_TOOL_OPTIONS", "WORKSPACEARTIFACTID", "CONDITIONVALUE",
	}, k)
}

// Parameter strings are ordinary exported values. They can only be set
// through the explicit declaration on this entry, never a free-form env map.
type RunParameter struct {
	Key         string   `json:"key"`
	Label       string   `json:"label,omitempty"`
	Help        string   `json:"help,omitempty"`
	Kind        string   `json:"kind"`
	Options     []string `json:"options,omitempty"`
	Required    bool     `json:"required,omitempty"`
	UseVariable bool     `json:"useVariable,omitempty"`
	MaxLength   int      `json:"maxLength,omitempty"`
	Default     any      `json:"defaultValue,omitempty"`
}

func (p RunParameter) Valid(v any) bool {
	if p.Kind == "NUMBER" {
		return flowsteps.Scalar("NUMBER", v)
	}
	if p.Kind == "BOOLEAN" {
		_, ok := v.(bool)
		return ok
	}
	s, ok := v.(string)
	if !ok || p.Required && strings.TrimSpace(s) == "" || strings.ContainsAny(s, "\r\n\x00") || unsafeInput(s) || utf8.RuneCountInString(s) > p.MaxLength {
		return false
	}
	return p.Kind == "TEXT" || p.Kind == "SELECT" && slices.Contains(p.Options, s)
}

func ReadRunParameters(config Object) ([]RunParameter, error) {
	if config["parameters"] == nil {
		return nil, nil
	}
	params := list(config, "parameters")
	if params == nil || len(params) > 12 {
		return nil, fmt.Errorf("每个入口最多声明 12 项运行参数")
	}
	result := make([]RunParameter, 0, len(params))
	seen := map[string]bool{}
	for _, raw := range params {
		e := publicationMap(raw)
		p := RunParameter{Key: str(e, "key"), Label: str(e, "label"), Help: str(e, "help"), Kind: str(e, "kind"), Required: e["required"] == true, UseVariable: e["useVariable"] == true, Default: e["defaultValue"], MaxLength: 256}
		if !publicationKey.MatchString(p.Key) || !safeGraphID(p.Key) || reservedParameter(p.Key) || seen[p.Key] {
			return nil, fmt.Errorf("运行参数名无效、重复或已保留")
		}
		seen[p.Key] = true
		if !slices.Contains([]string{"TEXT", "BOOLEAN", "SELECT", "NUMBER"}, p.Kind) || unsafeInput(p.Help) || unsafeInput(p.Label) {
			return nil, fmt.Errorf("请检查参数类型与说明，不可包含敏感信息")
		}
		if n, ok := e["maxLength"].(float64); ok {
			if n < 1 || n > 500 || float64(int(n)) != n || p.Kind != "TEXT" {
				return nil, fmt.Errorf("文本长度须在 1 至 500 之间")
			}
			p.MaxLength = int(n)
		}
		for _, item := range list(e, "options") {
			value, ok := item.(string)
			if !ok || p.Kind != "SELECT" || strings.TrimSpace(value) == "" || len(p.Options) >= 20 || utf8.RuneCountInString(value) > 80 || strings.ContainsAny(value, "\n\r\x00") || unsafeInput(value) || slices.Contains(p.Options, value) {
				return nil, fmt.Errorf("单选项须为不重复的非空短文本")
			}
			p.Options = append(p.Options, value)
		}
		if p.Kind == "SELECT" && len(p.Options) == 0 {
			return nil, fmt.Errorf("单选参数至少需要一个选项")
		}
		if p.Default != nil && (p.UseVariable || !p.Valid(p.Default)) {
			return nil, fmt.Errorf("参数默认值无效或与复用普通变量冲突")
		}
		result = append(result, p)
	}
	return result, nil
}
