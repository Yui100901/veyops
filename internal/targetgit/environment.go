package targetgit

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/transport"
)

var errEnvironment = errors.New("无法读取固定提交的环境文件，请检查文件类型、UTF-8 格式和 64 KiB 大小限制")
var environmentKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func EnvironmentKey(key string) bool {
	return environmentKey.MatchString(key) && !strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") && key != "__proto__" && key != "constructor" && key != "prototype"
}

func EnvironmentPath(file string) (string, error) {
	if file == "" || len(file) > 4096 || path.IsAbs(file) || strings.Contains(file, "\\") || strings.HasSuffix(file, "/") || len(file) >= 2 && file[1] == ':' || strings.ContainsFunc(file, func(r rune) bool { return r < 32 || r == 127 }) {
		return "", errEnvironment
	}
	for _, part := range strings.Split(file, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return "", errEnvironment
		}
	}
	file = path.Clean(file)
	if file == "." {
		return "", errEnvironment
	}
	return file, nil
}

// Environment reads only a regular Git blob from the exact commit, without
// consulting a mutable working directory. The cleartext only travels over SSH.
func Environment(c *transport.SSHClient, url, user, password, commit, file string) (map[string]string, error) {
	return EnvironmentWithIdentity(c, url, user, password, commit, file, nil)
}

func EnvironmentWithIdentity(c *transport.SSHClient, url, user, password, commit, file string, id *gitssh.Identity) (map[string]string, error) {
	normalized, err := EnvironmentPath(file)
	if err != nil || normalized != file {
		return nil, errEnvironment
	}
	p := input{Action: "file", Mode: "COMMIT", URL: url, Username: user, Password: password, Selected: commit, File: file, sshURL: id != nil, identity: id}
	var out bytes.Buffer
	var v Receipt
	if p.validate() != nil || p.execute(c, &out) != nil || json.Unmarshal(out.Bytes(), &v) != nil || v.Content == nil || v.CommitSHA != commit {
		return nil, errEnvironment
	}
	b, err := base64.StdEncoding.DecodeString(*v.Content)
	defer clear(b)
	if err != nil {
		return nil, errEnvironment
	}
	values, err := environmentValues(b)
	if err != nil {
		return nil, err
	}
	for key := range values {
		if password != "" && strings.Contains(key, password) {
			return nil, errEnvironment
		}
	}
	return values, nil
}

// Match node:util.parseEnv for plain values, export, comments, duplicate keys,
// quoted multiline strings and double-quoted \n. Never source a shell program.
func environmentValues(b []byte) (map[string]string, error) {
	if len(b) > 64<<10 || bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return nil, errEnvironment
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(b), "\ufeff"), "\r", "")
	out := map[string]string{}
	for text != "" {
		line, rest, _ := strings.Cut(text, "\n")
		text = rest
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) > 0 && slices.Contains([]byte{39, 34, 96}, value[0]) {
			quote := value[0]
			content, _, closed := strings.Cut(value[1:], string(quote))
			if !closed {
				if i := strings.IndexByte(text, quote); i >= 0 {
					content = value[1:] + "\n" + text[:i]
					_, text, _ = strings.Cut(text[i+1:], "\n")
					closed = true
				}
			}
			if closed {
				value = content
				if quote == 34 {
					value = strings.ReplaceAll(value, `\n`, "\n")
				}
			}
		} else {
			value, _, _ = strings.Cut(value, "#")
			value = strings.TrimSpace(value)
		}
		if EnvironmentKey(key) {
			out[key] = value
		}
	}
	return out, nil
}
