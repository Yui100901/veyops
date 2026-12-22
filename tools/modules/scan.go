package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/modules"
)

// Files in the former control and worker packages do not yet have package
// boundaries. Use their domain prefixes until extraction is complete.
var prefixes = []struct{ owner, prefixes string }{
	{"events", "resource_event"}, {"wss", "node_wss"}, {"mqtt", "node_mqtt"}, {"actions", "node_action node_group_actions node_dynamic node_batches"}, {"telemetry", "node_report node_property"}, {"https", "node_gateway node_identit"},
	{"resources", "resource_refs resource_providers resource_search"}, {"nodes", "node_ groups"}, {"access", "auth users resource_guard resource_policy resource_grant password team"},
	{"credentials", "credential"}, {"servers", "server ssh"}, {"notifications", "notification"},
	{"logs", "service_log log_ resource_log"}, {"monitor", "monitor service_alert service_location service_observation service_sampling service_queue incident address maintenance_window mount runtime_discovery external"},
	{"operations", "operation config_file file_ command plan schedule inspection saved target_"},
	{"delivery", "graph_git graph_artifact graph_release graph_first graph_image graph_checkout graph_service graph_history graph_registry graph_build graph_retained graph_capture graph_relay graph_slot image_rebuild rebuild service_protection service_repos service_delivery artifact release build git deployment repository source protection delivery retired environment"},
	{"flows", "graph_ trigger_ flow_ run_ canvas_"}, {"projects", "project"}, {"ai", "agent initial_provider"},
	{"containers", "container image docker package fleet media app_ registr"},
}

func sourceOwner(pkg, file string) string {
	if pkg == "control" || pkg == "taskworker" {
		for _, row := range prefixes {
			for _, p := range strings.Fields(row.prefixes) {
				if strings.HasPrefix(file, p) {
					return row.owner
				}
			}
		}
		return "core"
	}
	switch pkg {
	case "logextract":
		return "logs"
	case "devicesocket":
		return "wss"
	case "mqttlink":
		return "mqtt"
	case "addressprobe", "hostsnapshot", "mountscan":
		return "monitor"
	case "agentpolicy", "agentreceipt":
		return "ai"
	case "apptransfer", "dockerendpoint", "dockerinventory", "dockerrecreation", "imagearchive", "registryapi":
		return "containers"
	case "artifactretention", "buildargs", "buildreport", "deliveryexec", "depcache", "gitcheckout", "gitmetadata", "gitssh", "imagebuild", "release", "releasejournal", "targetgit", "workspace", "workspaceexec":
		return "delivery"
	case "device":
		return "nodes"
	case "catalog":
		return "resources"
	case "configfile", "schedule":
		return "operations"
	case "flowsteps", "flowjoin", "flowruntime", "graphadvance", "graphdraft", "graphwebhook", "rundecision", "runledger":
		return "flows"
	case "hostkey", "serverqueue":
		return "servers"
	case "notifymail", "tasknotice":
		return "notifications"
	case "secrets":
		return "credentials"
	}
	return "core"
}
func step(owner string) int {
	switch owner {
	case "resources", "access", "nodes", "credentials", "servers":
		return 2
	case "https":
		return 3
	case "telemetry", "events":
		return 4
	case "flows", "delivery":
		return 5
	case "actions", "operations":
		return 6
	case "projects":
		return 8
	case "monitor", "logs", "notifications":
		return 9
	}
	return 10
}

var sqlTable = regexp.MustCompile("(?i)\\b(insert(?: or (?:replace|ignore))? into|update|delete from|join|from)\\s+[\"`]?([a-z_][a-z0-9_]*)")
var taskLiteral = regexp.MustCompile(`(?i)\btask_type\s*=\s*'([A-Z_]+)'`)
var taskInsert = regexp.MustCompile(`(?is)insert\s+into\s+tasks\s*\(\s*id\s*,\s*task_type[^)]*\)\s*values\s*\([^,]+,\s*'([A-Z_]+)'`)
var upper = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

type report struct {
	edges         map[string]int
	timers, tasks map[string]bool
}

func (r *report) file(path string, src any) error {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, src, 0)
	if err != nil {
		return err
	}
	owner := sourceOwner(f.Name.Name, filepath.Base(path))
	for _, imp := range f.Imports {
		s, _ := strconv.Unquote(imp.Path.Value)
		if name, ok := strings.CutPrefix(s, "github.com/Yui100901/veyops/internal/"); ok {
			r.edges[fmt.Sprintf("import\t%s\t%s\t%s\t%s\t%s.API\t%d", path, owner, name, sourceOwner(name, ""), name, step(sourceOwner(name, "")))]++
		}
	}
	var fn string
	ast.Inspect(f, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			fn = x.Name.Name
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return false
			}
			s, _ := strconv.Unquote(x.Value)
			for _, m := range sqlTable.FindAllStringSubmatch(s, -1) {
				table := strings.ToLower(m[2])
				target := modules.Owner("table", table)
				op := "write"
				if strings.EqualFold(m[1], "from") || strings.EqualFold(m[1], "join") {
					op = "read"
				}
				if target == "" || target == owner {
					continue
				}
				r.edges[fmt.Sprintf("%s\t%s#%s\t%s\t%s\t%s\t%s.%s\t%d", op, path, fn, owner, table, target, target, map[bool]string{true: "Query", false: "Command"}[op == "read"], step(target))]++
			}
			for _, re := range []*regexp.Regexp{taskLiteral, taskInsert} {
				for _, m := range re.FindAllStringSubmatch(s, -1) {
					if m[1] != "PIPELINE" && modules.Owner("task", m[1]) == "" {
						err = fmt.Errorf("%s: unowned task %s", fs.Position(x.Pos()), m[1])
					}
				}
			}
		case *ast.CompositeLit:
			if id, ok := x.Type.(*ast.Ident); ok && id.Name == "operationSubmission" {
				for _, v := range x.Elts {
					kv, ok := v.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok || key.Name != "kind" {
						continue
					}
					if lit, ok := kv.Value.(*ast.BasicLit); ok {
						name, _ := strconv.Unquote(lit.Value)
						if modules.Owner("task", name) == "" {
							err = fmt.Errorf("%s: unowned task %s", fs.Position(x.Pos()), name)
						}
					}
				}
			}
		case *ast.BinaryExpr:
			field, ok := x.X.(*ast.SelectorExpr)
			if !ok || field.Sel.Name != "Kind" || path != "internal/taskworker/host.go" {
				break
			}
			if lit, ok := x.Y.(*ast.BasicLit); ok {
				name, _ := strconv.Unquote(lit.Value)
				if upper.MatchString(name) {
					if modules.Owner("task", name) == "" {
						err = fmt.Errorf("%s: unowned task %s", fs.Position(x.Pos()), name)
					}
					r.tasks[name] = true
				}
			}
		case *ast.CallExpr:
			if !strings.HasPrefix(path, "internal/bootstrap/") {
				break
			}
			if ident, ok := x.Fun.(*ast.Ident); ok && ident.Name == "periodicScan" && path != "internal/bootstrap/periodic.go" {
				err = fmt.Errorf("%s: timer bypasses scanSet", fs.Position(x.Pos()))
				break
			}
			fun, ok := x.Fun.(*ast.SelectorExpr)
			if !ok || fun.Sel.Name != "add" {
				break
			}
			id, ok := fun.X.(*ast.Ident)
			if !ok || id.Name != "scans" {
				break
			}
			var name string
			if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				name, _ = strconv.Unquote(lit.Value)
			}
			if modules.Owner("timer", name) == "" {
				err = fmt.Errorf("%s: unowned timer %s", fs.Position(x.Pos()), name)
			}
			r.timers[name] = true
		}
		return true
	})
	return err
}
func scan() (string, error) {
	r := report{map[string]int{}, map[string]bool{}, map[string]bool{}}
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		return r.file(filepath.ToSlash(path), nil)
	})
	if err != nil {
		return "", err
	}
	for _, e := range modules.Entries() {
		if e.Kind == "task" && !r.tasks[e.Name] || e.Kind == "timer" && !r.timers[e.Name] {
			return "", fmt.Errorf("unregistered %s %s", e.Kind, e.Name)
		}
	}
	// DDL must name an owner even before the first statement references it.
	re := regexp.MustCompile(`(?im)^\s*create table (?:if not exists )?"?([a-z0-9_]+)`)
	files, _ := filepath.Glob("internal/store/migrations/*.sql")
	for _, path := range append(files, "internal/store/baseline/sqlite.sql") {
		sql, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		for _, m := range re.FindAllStringSubmatch(string(sql), -1) {
			if modules.Owner("table", m[1]) == "" {
				return "", fmt.Errorf("%s: unowned table %s", path, m[1])
			}
		}
	}
	var lines []string
	for k, count := range r.edges {
		lines = append(lines, k+"\t"+strconv.Itoa(count))
	}
	slices.Sort(lines)
	return "kind\tlocation\tconsumer\tresource\towner\treplacement\tphase\tcount\n" + strings.Join(lines, "\n") + "\n", nil
}
