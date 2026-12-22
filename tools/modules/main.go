// Command modules regenerates the product ownership inventory from the routes
// the binary actually registers, rather than a hand-maintained list of APIs.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/bootstrap"
	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

var check = flag.Bool("check", false, "fail instead of rewriting generated files")

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func save(path, body string) {
	if *check {
		old, err := os.ReadFile(path)
		must(err)
		if string(old) != body {
			prev := map[string]bool{}
			for _, s := range strings.Split(string(old), "\n") {
				prev[s] = true
			}
			for _, s := range strings.Split(body, "\n") {
				if !prev[s] {
					must(fmt.Errorf("%s: unreviewed entry %s", path, s))
				}
			}
			must(fmt.Errorf("%s: stale inventory, regenerate and review", path))
		}
	} else {
		must(os.WriteFile(path, []byte(body), 0644))
	}
}

type recorder struct {
	chi.Router
	seen map[string]string
	err  error
}

var param = regexp.MustCompile(`\{[^}]+\}`)

func (r *recorder) MethodFunc(method, path string, h http.HandlerFunc) {
	key := method + " " + param.ReplaceAllString(path, "{}")
	if old, ok := r.seen[key]; ok {
		r.err = fmt.Errorf("duplicate route %s %s (already %s)", method, path, old)
	}
	r.seen[key] = path
	r.Router.MethodFunc(method, path, h)
}
func (r *recorder) Get(path string, h http.HandlerFunc)    { r.MethodFunc("GET", path, h) }
func (r *recorder) Post(path string, h http.HandlerFunc)   { r.MethodFunc("POST", path, h) }
func (r *recorder) Put(path string, h http.HandlerFunc)    { r.MethodFunc("PUT", path, h) }
func (r *recorder) Delete(path string, h http.HandlerFunc) { r.MethodFunc("DELETE", path, h) }
func (r *recorder) Patch(path string, h http.HandlerFunc)  { r.MethodFunc("PATCH", path, h) }

// Some migration switches mounted several domains. Split by canonical route
// pattern, never by matching an untrusted request path at run time.
func product(flag, route string) string {
	_, p, _ := strings.Cut(route, "/api/v1/")
	starts := func(s string) bool { return strings.HasPrefix(p, s) }
	has := func(s string) bool { return strings.Contains(p, s) }
	switch flag {
	case "auth":
		if starts("access/") && !starts("access/history") && !starts("access/catalog") && !starts("access/workspace") {
			return "delivery"
		}
	case "servers":
		switch {
		case (starts("nodes/") || has("/resources/grants/") || starts("service-monitors/")) && has("/logs"):
			return "logs"
		case has("/events") || has("/event-subscriptions") || starts("service-monitors/") && has("/timeline"):
			return "events"
		case starts("node-wss"):
			return "wss"
		case starts("node-mqtt"):
			return "mqtt"
		case starts("node-actions/"):
			return "actions"
		case starts("node-gateways") || has("/gateway") || has("/identities") || has("/access"):
			return "https"
		case starts("nodes/") && has("/reports") || has("/property-rules"):
			return "telemetry"
		case starts("node-") || starts("nodes"):
			return "nodes"
		case starts("tasks/") && !has("/command-reuse") && !has("/retry"):
			return "core"
		case starts("commands/") || starts("tasks/") || starts("saved-targets") || has("/configuration/"):
			return "operations"
		case has("/project-references"):
			return "delivery"
		}
	case "settings":
		if starts("artifact") {
			return "delivery"
		}
		if starts("run-retention") || has("execution-settings") {
			return "flows"
		}
	case "deployment-config":
		if starts("projects/{project}/workspace/operations") {
			return "flows"
		}
		if p == "projects/{project}/workspace/monitors" {
			return "monitor"
		}
		if p == "projects/archived" || p == "projects/{project}/restore" || starts("projects/{project}/workspace") || p == "projects" || p == "projects/{project}" || has("/resource-references") || has("/variables") && starts("projects/") && !has("/services/") {
			return "projects"
		}
	case "service-log-collector", "service-log-views":
		if !has("/logs/") {
			return "monitor"
		}
	case "execution-graphs":
		if has("/inspect-release") || has("first-release") {
			return "delivery"
		}
	}
	return modules.Owner("legacy", flag)
}
func inventory() (string, []string, error) {
	var buf bytes.Buffer
	if err := bootstrap.WriteRoutes(&buf); err != nil {
		return "", nil, err
	}
	var m map[string][]string
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		return "", nil, err
	}
	rec := &recorder{Router: chi.NewRouter(), seen: map[string]string{}}
	flags, _ := control.Modules("*")
	control.New(nil, false).Register(rec, flags, bootstrap.Version)
	if rec.err != nil {
		return "", nil, rec.err
	}
	var rows, base []string
	for path, old := range m {
		var name string
		for _, alias := range old {
			_, flag, ok := strings.Cut(alias, "=")
			if !ok {
				flag = alias
			}
			owner := product(flag, path)
			if owner == "" || name != "" && name != owner {
				return "", nil, fmt.Errorf("%s: unknown or conflicting owner %q/%q", path, name, owner)
			}
			name = owner
			if !strings.HasPrefix(alias, "GO_CONTROL_MODULES=") {
				method, pattern, _ := strings.Cut(path, " ")
				rec.MethodFunc(method, pattern, func(http.ResponseWriter, *http.Request) {})
			}
		}
		if rec.seen[param.ReplaceAllString(path, "{}")] == "" {
			return "", nil, fmt.Errorf("%s missing in full registration", path)
		}
		rows = append(rows, name+"\t"+path+"\t"+strings.Join(old, ","))
		base = append(base, "api "+path)
	}
	if rec.err != nil {
		return "", nil, rec.err
	}
	if len(m) != len(rec.seen) {
		return "", nil, fmt.Errorf("route inventory has %d entries; %d registered", len(m), len(rec.seen))
	}
	slices.Sort(rows)
	return strings.Join(rows, "\n") + "\n", base, nil
}
func graph() string {
	var b strings.Builder
	b.WriteString("# 产品模块依赖与扩展点\n\n由 `go run ./tools/modules` 生成。实线指向必需模块，虚线指向可选模块。可选模块缺失时，只停用所列模块提供的相应能力。\n\n```mermaid\ngraph LR\n")
	for _, d := range modules.Definitions() {
		fmt.Fprintf(&b, "  %s[%s]\n", d.ID, d.Label)
	}
	for _, d := range modules.Definitions() {
		for _, v := range d.Requires {
			fmt.Fprintf(&b, "  %s --> %s\n", d.ID, v)
		}
		for _, v := range d.Optional {
			fmt.Fprintf(&b, "  %s -.-> %s\n", d.ID, v)
		}
	}
	b.WriteString("```\n\n| 标识 | 模块 | 提供能力 | 消费必需模块 | 消费可选模块 |\n| --- | --- | --- | --- | --- |\n")
	for _, d := range modules.Definitions() {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", d.ID, d.Label, strings.Join(d.Provides, "、"), strings.Join(d.Requires, "、"), strings.Join(d.Optional, "、"))
	}
	b.WriteString("\n[入口及旧开关](../internal/modules/routes.tsv) · [任务、计时器、订阅、界面、工具与表](../internal/modules/entries.txt) · [耦合清单及替代接口](../tools/modules/edges.tsv) · [装配与检查](modules.md)\n")
	return b.String()
}
func main() {
	flag.Parse()
	must(modules.Validate(modules.Definitions(), modules.Entries()))
	routes, base, err := inventory()
	must(err)
	for _, name := range control.ModuleNames() {
		if modules.Owner("legacy", name) == "" {
			must(fmt.Errorf("control/modules.go: unknown owner %s", name))
		}
	}
	var legacy map[string][]string
	dat, err := os.ReadFile("tools/migration-baseline/modules.json")
	must(err)
	must(json.Unmarshal(dat, &legacy))
	for name := range legacy {
		if modules.Owner("migration", name) == "" {
			must(fmt.Errorf("migration-baseline: unknown owner %s", name))
		}
	}
	for _, e := range modules.Entries() {
		if e.Kind == "task" || e.Kind == "timer" {
			base = append(base, e.Kind+" "+e.Name)
		}
	}
	frozen, err := os.ReadFile("tools/modules/standalone-v1.txt")
	must(err)
	for _, line := range strings.Split(strings.TrimSpace(string(frozen)), "\n") {
		if !slices.Contains(base, line) {
			must(fmt.Errorf("baseline entry lost: %s", line))
		}
	}
	edges, err := scan()
	must(err)
	save("tools/modules/edges.tsv", edges)
	save("internal/modules/routes.tsv", routes)
	save("docs/module-map.md", graph())
	fmt.Printf("checked %d routes, %d product modules, %d bindings, %d dependencies\n", strings.Count(routes, "\n"), len(modules.Definitions()), len(modules.Entries()), strings.Count(edges, "\n")-1)
}
