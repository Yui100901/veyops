package control

import (
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
)

const (
	listServerImagesTool = "list_server_images"
	browseRegistryTool   = "browse_image_registry"
)

func agentServerImageSchema() object {
	return object{"type": "function", "function": object{
		"name": listServerImagesTool, "description": "读取指定服务器上的镜像。按镜像 ID、标签或摘要搜索，每页 25 条。使用 next 作为下一页 offset。操作镜像时使用完整 imageId 和 tags 中的实际标签。",
		"parameters": object{"type": "object", "additionalProperties": false,
			"properties": object{"serverId": object{"type": "string"}, "keyword": object{"type": "string"}, "offset": object{"type": "integer", "minimum": 0}},
			"required":   []string{"serverId"}},
	}}
}

func agentRegistrySchema() object {
	return object{"type": "function", "function": object{
		"name": browseRegistryTool, "description": "不传参数列出镜像仓库。指定 registryId 浏览镜像库，增加 repository 列出标签，after 可翻页。仅在需要仓库实况时使用。目录产物或起草运行时选版无需查询。读取失败表示未核实，不代表仓库为空。",
		"parameters": object{"type": "object", "additionalProperties": false,
			"properties": object{"registryId": object{"type": "string"}, "repository": object{"type": "string"}, "after": object{"type": "string"}},
			"required":   []string{}},
	}}
}

// A server or registry may hold images shared by several projects. Restrict
// their artifact associations separately, including registry catalog pages.
func (turn *chatTurn) imageLinks(scopes map[string]proposalScope, tool string, hosts []string) func([]object) []object {
	return func(links []object) []object {
		out := []object{}
		for _, link := range links {
			project := field(link, "projectId")
			if project != "" && project != systemProject && (turn.project == "" || turn.project == project) && checkToolScope(scopes, tool, project, hosts, nil) == nil {
				out = append(out, link)
			}
		}
		return out
	}
}

func agentImagePage(inventory object, keyword string, offset int64, filter func([]object) []object) object {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	match := func(v string) bool { return strings.Contains(strings.ToLower(v), keyword) }
	page := []dockerinventory.Image{}
	var total int64
	for _, row := range inventory["items"].([]dockerinventory.Image) {
		if !match(row.ID) && !slices.ContainsFunc(row.Tags, match) && !slices.ContainsFunc(row.Digests, match) {
			continue
		}
		if total >= offset && len(page) < 25 {
			row.EngineID = ""
			row.Artifacts = filter(row.Artifacts)
			page = append(page, row)
		}
		total++
	}
	inventory["items"], inventory["total"] = page, total
	if offset+25 < total {
		inventory["next"] = offset + 25
	}
	return inventory
}

func (turn *chatTurn) listServerImages(q *request, args object) (any, error) {
	id := strings.ToLower(field(args, "serverId"))
	offset, number := args["offset"].(float64)
	keyword, text := args["keyword"].(string)
	_, hasOffset := args["offset"]
	_, hasKeyword := args["keyword"]
	if !known(args, "serverId", "keyword", "offset") || !agentPolicyID(id) || hasKeyword && !text || hasOffset && (!number || offset < 0 || offset > 1<<53-1 || math.Trunc(offset) != offset) {
		return nil, reject(400, "镜像清单参数无效")
	}
	switch field(turn.page, "kind") {
	case "":
	case "COMMAND_TARGETS":
		if !slices.Contains(items(turn.page["serverIds"]), any(id)) {
			return nil, reject(403, "服务器不在当前运维选择范围内")
		}
	default:
		return nil, reject(403, "当前页面不允许读取服务器镜像")
	}
	hosts := []string{id}
	var scopes map[string]proposalScope
	lookup := func(r *request) (any, error) {
		var err error
		scopes, err = r.proposalScopes()
		if err != nil {
			return nil, err
		}
		if err = checkToolScope(scopes, listServerImagesTool, turn.project, hosts, nil); err != nil {
			return nil, err
		}
		targets, err := r.sshTargets(hosts)
		if err != nil {
			return nil, err
		}
		return targets[0], nil
	}
	raw, err := turn.read(q, lookup)
	if err != nil {
		return nil, err
	}
	target := raw.(sshTarget)
	recheck := func() error {
		current, err := turn.read(q, lookup)
		if err != nil {
			return err
		}
		if current.(sshTarget) != target {
			return reject(409, "服务器或凭据在读取镜像期间发生变化")
		}
		return nil
	}
	probe := *q
	probe.sshGuard = recheck
	inventory, err := probe.imageInventoryFor(target, recheck)
	if err != nil {
		return nil, err
	}
	return agentImagePage(inventory, keyword, int64(offset), turn.imageLinks(scopes, listServerImagesTool, hosts)), nil
}

func (turn *chatTurn) browseImageRegistry(q *request, args object) (any, error) {
	if field(turn.page, "kind") != "" {
		return nil, reject(403, "当前页面不允许浏览镜像仓库")
	}
	id, repo, after := strings.ToLower(field(args, "registryId")), field(args, "repository"), field(args, "after")
	_, tags := args["repository"]
	_, paged := args["after"]
	if !known(args, "registryId", "repository", "after") || len(args) > 0 && !agentPolicyID(id) || tags && !registryapi.ValidName(repo, false) || paged && !registryapi.ValidName(after, tags) {
		return nil, reject(400, "镜像仓库参数无效")
	}
	type grant struct {
		row     object
		binding usageBinding
		scopes  map[string]proposalScope
	}
	lookup := func(r *request) (any, error) {
		scopes, err := r.proposalScopes()
		if err != nil {
			return nil, err
		}
		if err = checkToolScope(scopes, browseRegistryTool, turn.project, nil, nil); err != nil {
			return nil, err
		}
		if id == "" {
			return r.rows(`select id,name,registry_url as "registryUrl" from registries order by created_at desc,id`)
		}
		row, err := r.registryRow(id, false)
		if err != nil {
			return nil, err
		}
		binding, err := r.registryBinding(row)
		if err != nil {
			return nil, err
		}
		return grant{row, binding, scopes}, nil
	}
	raw, err := turn.read(q, lookup)
	if err != nil || id == "" {
		return raw, err
	}
	g := raw.(grant)
	// Keep remote I/O outside database snapshots. Authorize both the lookup
	// and the response, including the exact credential used by the client.
	page, err := q.registryImagePage(g.row, g.binding, repo, after, turn.imageLinks(g.scopes, browseRegistryTool, nil))
	if err != nil {
		var bad *problem
		if !errors.As(err, &bad) || bad.status != 502 {
			return nil, err
		}
		if cause := q.Context().Err(); cause != nil {
			return nil, cause
		}
		// A registry is optional when drafting against project definitions.
		// Store a redacted failure, never an empty catalog or a partial page.
		// Revalidate the grant below on failure as well as success.
		page = object{"available": false, "error": "镜像仓库读取失败，实际镜像与标签尚未核实。请核对仓库和访问权限。不能据此判断镜像存在或缺失。"}
	}
	current, err := turn.read(q, lookup)
	if err != nil {
		return nil, err
	}
	c := current.(grant)
	if c.binding.stamp != g.binding.stamp || c.row["cache_revision"] != g.row["cache_revision"] || c.row["registry_url"] != g.row["registry_url"] || c.row["credential_id"] != g.row["credential_id"] {
		return nil, reject(409, "镜像仓库或凭据在读取期间发生变化")
	}
	return page, nil
}
