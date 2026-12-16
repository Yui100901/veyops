package control

import (
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
)

// Freeze only the original checkout basename. Reusing a template must still
// work after a source repository is archived or its clone URL changes.
func (q *request) templateCheckoutRoots(project string, canvas object) (object, error) {
	var ids []string
	for _, n := range items(canvas["nodes"]) {
		for _, source := range items(at(n, "start", "sources")) {
			if id := field(obj(source), "repositoryId"); id != "" {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.rows("select id,clone_url from repositories where project_id=? and id in ("+q.listParam()+")", project, encode(ids))
	if err != nil {
		return nil, err
	}
	roots := object{}
	for _, row := range rows {
		if root := graphCheckoutDirectory(field(row, "clone_url")); root != "" {
			roots[field(row, "id")] = root
		}
	}
	return roots, nil
}

// Only workspace-relative working directories belong here. Dockerfile paths
// are relative to the build context, and scripts and literals are opaque.
func (b *templateBinder) rebaseCheckoutPaths(canvas, roots object) error {
	if len(roots) == 0 {
		return nil
	}
	def, err := graphdraft.Compile(canvas, true)
	if err != nil {
		return graphIssue(err)
	}
	// A node can belong to several entries. Resolve every owner's intended
	// path before mutating the shared node, including owners without a checkout.
	type change struct {
		config    object
		key, path string
	}
	paths := map[string]change{}
	for _, flow := range items(def["flows"]) {
		nodes := items(at(flow, "nodes"))
		start := findObject(nodes, "type", "START")
		checkout := field(findObject(nodes, "type", "CHECKOUT"), "id")
		graph := newDraftReview(obj(flow), nil, nil, nil, nil)
		mapped := map[string]string{}
		for _, raw := range items(at(start, "start", "sources")) {
			source := obj(raw)
			repo := b.sourceRepos[[2]string{field(start, "id"), field(source, "id")}]
			root := field(roots, repo)
			if root == "" {
				continue
			}
			dest := b.targetRoots[field(source, "repositoryId")]
			if prev, ok := mapped[root]; ok && prev != dest {
				return reject(400, "入口「"+field(start, "name")+"」有多个同名检出目录，请在模板中核对仓库与工作目录")
			}
			mapped[root] = dest
		}
		for _, raw := range nodes {
			node := obj(raw)
			id := field(node, "id")
			var config object
			var key string
			switch node["type"] {
			case "BUILD":
				config, key = obj(node["build"]), "repoPath"
			case "SHELL", "CHECK":
				config, key = obj(node["shell"]), "directory"
			default:
				continue
			}
			dir := field(config, key)
			if dir == "" {
				continue
			}
			root, _, _ := strings.Cut(dir, "/")
			next := dir
			if dest := mapped[root]; dest != "" && dest != root && checkout != "" && graph.reaches(checkout, id, "") {
				if graph.reaches(field(start, "id"), id, checkout) {
					return reject(400, "节点「"+field(node, "name")+"」并非所有路径都经过代码拉取，请明确工作目录")
				}
				next = dest + strings.TrimPrefix(dir, root)
			}
			if previous, seen := paths[id]; seen && previous.path != next {
				return reject(400, "共享节点「"+field(node, "name")+"」的工作目录在不同入口中不一致，请统一检出目录或拆分该节点")
			}
			paths[id] = change{config, key, next}
		}
	}
	for _, v := range paths {
		v.config[v.key] = v.path
	}
	return nil
}
