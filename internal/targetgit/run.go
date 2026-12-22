// Package targetgit resolves and materializes commits using Git on a pinned SSH host.
package targetgit

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/transport"
	"io"
	"net"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

//go:embed git.sh
var script string
var sha = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
var stage = regexp.MustCompile(`/\.runs/[0-9a-f-]{36}/checkout-[0-9a-f-]{36}$`)

type input struct {
	sshURL   bool
	identity *gitssh.Identity
	Target   struct {
		Host, Username, HostKeyFingerprint string
		Port                               int
	}
	Credential                                                                         map[string]string
	URL, Username, Password, Action, Mode, Selected, EventRef, EventSHA, Staging, File string
	Full                                                                               bool
}
type Receipt struct {
	CommitSHA   string  `json:"commitSha"`
	Branch      string  `json:"branch,omitempty"`
	Tag         string  `json:"tag,omitempty"`
	EventPinned bool    `json:"eventPinned,omitempty"`
	Shallow     bool    `json:"shallow"`
	Content     *string `json:"content,omitempty"`
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	var p input
	if e := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&p); e != nil {
		return errors.New("无效的目标 Git 请求")
	}
	if e := p.validate(); e != nil {
		return e
	}
	t := p.Target
	c, _, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Credential)
	if e != nil {
		return e
	}
	defer c.Close()
	return p.execute(c, out)
}

func (p input) validate() error {
	u, e := url.Parse(p.URL)
	if p.sshURL {
		if !gitssh.Valid(p.URL) || p.Username != "" || p.Password != "" {
			return errors.New("无效的 Git SSH 连接")
		}
	} else if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return errors.New("无效的仓库地址")
	}
	for _, s := range []string{p.URL, p.Username, p.Password, p.Selected, p.EventRef, p.EventSHA, p.Staging, p.File} {
		if strings.ContainsAny(s, "\r\n\x00") {
			return errors.New("无效的目标 Git 参数")
		}
	}
	if (p.Mode != "BRANCH" && p.Mode != "TAG" && p.Mode != "COMMIT") || (p.Mode == "COMMIT" && !sha.MatchString(p.Selected)) || (p.EventSHA != "" && !sha.MatchString(p.EventSHA)) {
		return errors.New("无效的 Git 引用")
	}
	switch p.Action {
	case "resolve":
	case "checkout":
		if p.Mode != "COMMIT" || !path.IsAbs(p.Staging) || path.Clean(p.Staging) != p.Staging || !stage.MatchString(p.Staging) {
			return errors.New("无效的检出位置")
		}
	case "file":
		if p.Mode != "COMMIT" || path.IsAbs(p.File) || path.Clean(p.File) != p.File || len(p.File) > 4096 {
			return errors.New("无效的仓库文件")
		}
		for _, part := range strings.Split(p.File, "/") {
			if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
				return errors.New("无效的仓库文件")
			}
		}
	default:
		return errors.New("无效的目标 Git 操作")
	}
	return nil
}

func (p input) arguments() []string {
	depth := "shallow"
	if p.Full {
		depth = "full"
	}
	argv := []string{"timeout", "290", "sh", "-c", script, "veyops-target-git", p.Action, p.URL, p.Mode, p.Selected, p.EventRef, p.EventSHA, p.Staging, depth, p.File}
	for i := range argv {
		argv[i] = quote(argv[i])
	}
	return argv
}

func (p input) execute(c *transport.SSHClient, out io.Writer) error {
	s, e := c.NewSession()
	if e != nil {
		return errors.New("不能打开目标 Git 会话")
	}
	defer s.Close()
	if p.sshURL {
		if !p.identity.Matches(p.URL) {
			return errors.New("请检查仓库与 Git SSH 部署密钥的绑定")
		}
		release, e := c.Git.Attach(c.Client, s, p.identity)
		if e != nil {
			return e
		}
		defer release()
		s.Stdin = strings.NewReader(p.identity.HostKey() + "\n\n")
	} else {
		s.Stdin = strings.NewReader(p.Username + "\n" + p.Password + "\n")
	}
	r, e := s.StdoutPipe()
	if e != nil {
		return e
	}
	argv := p.arguments()
	if e = s.Start(strings.Join(argv, " ")); e != nil {
		return errors.New("目标 Git 未启动")
	}
	limit := 16384
	if p.Action == "file" {
		limit = 90 * 1024
	}
	b, e := io.ReadAll(io.LimitReader(r, int64(limit+1)))
	if e != nil || len(b) > limit {
		return errors.New("目标 Git 回执超限")
	}
	if e = s.Wait(); e != nil {
		if p.sshURL {
			return errors.New("执行机 Git SSH 读取失败，请核对 Git、OpenSSH、代理转发、固定主机公钥和仓库权限")
		}
		return errors.New("目标服务器无法读取仓库或固定提交")
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	fields := 5
	if p.Action == "file" {
		fields = 6
	}
	if len(lines) != fields || !sha.MatchString(lines[0]) || (p.Mode == "COMMIT" && p.Selected != lines[0]) {
		return errors.New("目标 Git 回执无效")
	}
	v := Receipt{CommitSHA: lines[0], Branch: lines[1], Tag: lines[2], EventPinned: lines[3] == "true", Shallow: lines[4] == "true"}
	if p.Action == "file" && lines[5] != "missing" {
		data, ok := strings.CutPrefix(lines[5], "blob:")
		decoded, err := base64.StdEncoding.DecodeString(data)
		if !ok || err != nil || len(decoded) > 65536 {
			return errors.New("仓库文件回执无效")
		}
		v.Content = &data
	}
	return json.NewEncoder(out).Encode(v)
}
