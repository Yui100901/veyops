// Package mqttlink implements a client of an external MQTT 5 broker.
// Application identity, device authorization and task state live in control.
package mqttlink

import (
	"errors"
	"regexp"
	"strings"
)

type Config struct {
	Transport string            `json:"transport,omitempty"`
	Path      string            `json:"path,omitempty"`
	Origin    string            `json:"origin"`
	Address   string            `json:"address"`
	Username  string            `json:"username"`
	Prefix    string            `json:"prefix"`
	Topics    map[string]string `json:"topics"`
}

var topicPart = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,47}$")

func DefaultTopics() map[string]string {
	return map[string]string{"REPORT": "report", "EVENT": "event", "LOG": "log", "STATE": "state", "COMMAND": "command", "PROGRESS": "progress", "RECEIPT": "receipt"}
}

// A static prefix and fixed final segment leave exactly one identity
// segment. A mapping cannot move the wildcard, use $share, or cross topics.
func (c *Config) Normalize() error {
	switch c.Transport {
	case "", "TLS":
		c.Transport = "TLS"
		if c.Path != "" {
			return errors.New("原生 MQTT 不使用 WebSocket 路径")
		}
	case "WSS":
		if c.Path == "" {
			c.Path = "/mqtt"
		}
		parts := strings.Split(c.Path, "/")
		if len(parts) < 2 || len(parts) > 9 || parts[0] != "" {
			return errors.New("请提供以 / 开头的固定 WebSocket 路径")
		}
		for _, v := range parts[1:] {
			if !topicPart.MatchString(v) {
				return errors.New("WebSocket 路径不得包含空段、参数、转义或上级目录")
			}
		}
	default:
		return errors.New("只允许 MQTT TLS 或 MQTT over WSS")
	}

	invalid := errors.New("主题需为 1 至 4 段固定前缀和不重复的消息名称，仅限字母数字、点、短横和下划线")
	if c.Prefix == "" {
		c.Prefix = "veyops/v1"
	}
	parts := strings.Split(c.Prefix, "/")
	if len(parts) > 4 {
		return invalid
	}
	for _, s := range parts {
		if !topicPart.MatchString(s) {
			return invalid
		}
	}
	topics := DefaultTopics()
	for k, v := range c.Topics {
		if topics[k] == "" || !topicPart.MatchString(v) {
			return invalid
		}
		topics[k] = v
	}
	used := map[string]bool{}
	for _, s := range topics {
		if used[s] {
			return invalid
		}
		used[s] = true
	}
	c.Topics = topics
	return nil
}

func (c Config) Topic(id, kind string) string { return c.Prefix + "/" + id + "/" + c.Topics[kind] }

func (c Config) Decode(topic string) (external, kind string) {
	path, ok := strings.CutPrefix(topic, c.Prefix+"/")
	if !ok {
		return "", ""
	}
	id, end, ok := strings.Cut(path, "/")
	if !ok || id == "" || len(id) > 128 || strings.ContainsAny(id, "+#$") {
		return "", ""
	}
	for k, s := range c.Topics {
		if end == s {
			return id, k
		}
	}
	return "", ""
}
