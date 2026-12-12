package taskworker

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

type Node struct {
	ID, Type, Fact string
	Value          *string
	Step
}
type Edge struct {
	From, To string
	When     *string
}
type Chain struct {
	Nodes []Node
	Edges []Edge
}

const factsProbe = `export LC_ALL=C
printf 'os=%s\n' "$(awk -F= '$1 == "ID" {gsub(/"/,"",$2);print $2;exit}' /etc/os-release 2>/dev/null)"
for tool in apt-get dnf yum zypper apk pacman; do
  if command -v "$tool" >/dev/null 2>&1; then printf '%s=available\n' "$tool"; fi
done
printf 'probeComplete=1\n'`

func facts(output string) (map[string]string, error) {
	values := map[string]string{}
	for line := range strings.SplitSeq(output, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && !strings.Contains(v, "=") {
			values[k] = v
		}
	}
	if values["probeComplete"] != "1" {
		return nil, errors.New("未收到完整的主机探查结果")
	}
	order := []string{"apt-get", "dnf", "yum", "zypper", "apk", "pacman"}
	switch values["os"] {
	case "debian", "ubuntu", "linuxmint":
		order = []string{"apt-get"}
	case "fedora", "ol", "rhel", "rocky", "centos":
		order = []string{"dnf", "yum"}
	case "alpine":
		order = []string{"apk"}
	case "arch", "manjaro":
		order = []string{"pacman"}
	case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles":
		order = []string{"zypper"}
	}
	f := map[string]string{"OS": values["os"]}
	for _, k := range order {
		if values[k] == "available" {
			f["PACKAGE_MANAGER"] = k
			break
		}
	}
	return f, nil
}
func (c *Chain) resolve(f map[string]string) ([]Step, error) {
	invalid := errors.New("运维命令链无有效结束路径")
	nodes := map[string]Node{}
	edges := map[string][]Edge{}
	start := ""
	for _, n := range c.Nodes {
		if _, dup := nodes[n.ID]; dup || n.ID == "" {
			return nil, invalid
		}
		nodes[n.ID] = n
		if n.Type == "START" {
			if start != "" {
				return nil, invalid
			}
			start = n.ID
		}
	}
	for _, e := range c.Edges {
		edges[e.From] = append(edges[e.From], e)
	}
	var steps []Step
	id := start
	visited := map[string]bool{}
	for id != "" && !visited[id] {
		visited[id] = true
		n := nodes[id]
		links := edges[id]
		switch n.Type {
		case "END":
			return steps, nil
		case "COMMAND", "START", "JOIN":
			if len(links) != 1 {
				return nil, invalid
			}
			if n.Type == "COMMAND" {
				if strings.TrimSpace(n.Command) == "" {
					return nil, invalid
				}
				s := n.Step
				s.Key = id
				steps = append(steps, s)
			}
			id = links[0].To
		case "CONDITION":
			if n.Value == nil && !slices.Contains([]string{"OS", "PACKAGE_MANAGER"}, n.Fact) {
				return nil, invalid
			}
			value := f[n.Fact]
			if n.Value != nil {
				value = *n.Value
			}
			id = ""
			for _, l := range links {
				if l.When == nil {
					id = l.To
				} else if (n.Value != nil || value != "") && *l.When == value {
					id = l.To
					break
				}
			}
		default:
			return nil, invalid
		}
	}
	return nil, invalid
}
func (p Plan) route(ctx context.Context, t Target, exec Execute, check func(context.Context) error) ([]Step, Result) {
	if p.OperationChain == nil {
		return p.Steps, success()
	}
	f := map[string]string{}
	if slices.ContainsFunc(p.OperationChain.Nodes, func(n Node) bool { return n.Type == "CONDITION" && n.Value == nil }) {
		probe, cancel := context.WithTimeout(ctx, min(time.Duration(p.Timeout)*time.Second, 15*time.Second))
		defer cancel()
		var buf bytes.Buffer
		r := exec(probe, t, factsProbe, func(b []byte) error {
			if buf.Len()+len(b) > 4096 {
				return errors.New("主机探查输出过长")
			}
			_, e := buf.Write(b)
			return e
		}, check)
		if r.Status != "SUCCESS" {
			return nil, r
		}
		var e error
		f, e = facts(buf.String())
		if e != nil {
			return nil, failed("", e.Error())
		}
	}
	steps, e := p.OperationChain.resolve(f)
	if e != nil {
		return nil, failed("", e.Error())
	}
	return steps, success()
}
