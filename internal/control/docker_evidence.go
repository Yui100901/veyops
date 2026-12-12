package control

import (
	"context"
	"crypto/rand"
	"regexp"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/go-chi/chi/v5"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"
)

// Keep all diagnostic reads on the same endpoint revision. A missing sample
// is different from a measured zero or an empty, complete inventory.
func (q *request) fleetDoctor() (any, error) {
	b, err := q.body("serverIds", "registryId", "imageId", "containerId", "logs")
	if err != nil {
		return nil, err
	}
	ids, err := fileIDs(b["serverIds"], false)
	if err != nil {
		return nil, err
	}
	logs, ok := b["logs"].(bool)
	if len(ids) > 20 || b["logs"] != nil && !ok || b["registryId"] != nil && !buildFilterID(field(b, "registryId")) ||
		b["imageId"] != nil && !dockerinventory.ImageID.MatchString(field(b, "imageId")) ||
		b["containerId"] != nil && !dockerinventory.ContainerID.MatchString(field(b, "containerId")) {
		return nil, reject(400, "诊断目标、日志选项或资源编号无效")
	}
	for _, raw := range items(b["serverIds"]) {
		if !buildFilterID(raw.(string)) {
			return nil, reject(400, "服务器编号无效")
		}
	}
	ctx, cancel := context.WithTimeout(q.Context(), 3*time.Minute)
	defer cancel()
	rows := make([]object, len(ids))
	result := object{"servers": rows, "budget": "每台最多 24 个镜像、16 个容器重启计数。勾选时最多采样前 3 台各 2 个容器的最近 20 行日志。"}
	if id := field(b, "registryId"); id != "" {
		result["registry"] = q.registryObservation(id)
	}
	var jobs errgroup.Group
	jobs.SetLimit(4)
	for i, id := range ids {
		jobs.Go(func() error {
			// Each concurrent log check has its own request and server route scope.
			r := *q
			route := chi.NewRouteContext()
			route.URLParams.Add("id", id)
			r.Request = q.WithContext(context.WithValue(ctx, chi.RouteCtxKey, route))
			rows[i] = r.dockerEvidenceFor(id, field(b, "imageId"), field(b, "containerId"), logs && i < 3)
			return nil
		})
	}
	_ = jobs.Wait()
	actor := q.user
	if err = q.authorize(signed, false); err != nil {
		return nil, err
	}
	if q.user.Role != actor.Role || q.user.ID != actor.ID {
		return nil, reject(403, "角色已变化，请重新读取")
	}
	return result, nil
}

func (q *request) registryObservation(id string) object {
	result := object{"source": "管理端 → Registry", "at": now(), "success": false, "authenticated": false, "message": "无法读取 Registry 或凭据"}
	row, e := q.registryRow(id, false)
	if e != nil {
		return result
	}
	binding, e := q.registryBinding(row)
	if e != nil {
		return result
	}
	user, pass, e := q.openRegistryBinding(binding)
	if e != nil {
		return result
	}
	ok, auth := registryapi.Verify(q.Context(), field(row, "registry_url"), user, pass, q.api.RegistryTransport)
	current, e := q.registryRow(id, false)
	if e != nil || current["cache_revision"] != row["cache_revision"] {
		return result
	}
	again, e := q.registryBinding(current)
	if e != nil || again.row["nonce"] != binding.row["nonce"] {
		return result
	}
	result["success"], result["authenticated"] = ok, auth
	switch {
	case !ok:
		result["message"] = "无法验证 Registry V2，请检查地址、凭据和证书"
	case auth:
		result["message"] = "连接与认证成功"
	case user != "":
		result["message"] = "连接成功，仓库允许匿名访问，本次未验证凭据"
	default:
		result["message"] = "匿名连接成功"
	}
	return result
}

func (q *request) dockerEvidenceFor(id, image, container string, logs bool) object {
	original, err := q.dockerTarget()
	if err != nil {
		return reportFailure(id, err)
	}
	row := q.imageReportFor(id)
	observation := object{"source": "主机监控采样", "at": nil, "status": "未采集"}
	hosts, err := q.rows("select enabled,sampled_at,failures from monitor_hosts where server_id=?", id)
	if err != nil {
		observation["status"] = "未知"
	} else if len(hosts) > 0 {
		host := hosts[0]
		observation["at"] = host["sampled_at"]
		if host["enabled"] == int64(1) {
			switch {
			case host["failures"] != int64(0):
				observation["status"] = "最近采样失败"
			case host["sampled_at"] != nil:
				observation["status"] = "可读"
			default:
				observation["status"] = "未知"
			}
		}
	}
	row["hostObservation"] = observation
	report, ok := row["report"].(*imageReport)
	if !ok {
		return row
	}
	// Only the runtime log reader has the platform redaction scope.
	row["doctor"] = q.hostDoctor(id, report.Engine, false)
	targets := slices.Clone(report.Containers)
	slices.SortStableFunc(targets, func(a, b object) int { return focusOrder(field(a, "id"), field(b, "id"), container) })
	var layers object
	if err = q.withDockerSocket(q.Context(), original, func(d dockerendpoint.Dial) error {
		c, e := dockerendpoint.Open(original.Socket, d)
		if e != nil {
			return e
		}
		defer c.Close()
		ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
		defer cancel()
		layers, e = collectEvidenceLayers(ctx, c, report.Engine, image, targets)
		return e
	}); err == nil {
		volumes := []object{}
		for _, volume := range report.Volumes {
			volumes = append(volumes, selectFields(volume, "name", "bytes"))
		}
		layers["volumes"] = volumes
		row["layer"] = layers
	}
	samples := []object{}
	if logs && q.api.Vault != nil {
		for _, target := range targets[:min(2, len(targets))] {
			samples = append(samples, q.evidenceLog(original, report.Engine, field(target, "id")))
		}
	}
	row["logs"] = samples
	if err = q.verifyDocker(original); err != nil {
		return reportFailure(id, err)
	}
	return row
}

func focusOrder(a, b, focus string) int {
	if a != b && a == focus {
		return -1
	}
	if a != b && b == focus {
		return 1
	}
	return 0
}

var evidenceMatch = regexp.MustCompile("(?i)error|exception|failed|fatal|warn|错误|失败")

func nearbyEvidence(lines []string) []object {
	out := []object{}
	for i, line := range lines {
		if slices.ContainsFunc(lines[max(0, i-1):min(i+2, len(lines))], evidenceMatch.MatchString) {
			chars := []rune(line)
			out = append(out, object{"line": i + 1, "text": string(chars[:min(len(chars), 512)])})
			if len(out) == 10 {
				break
			}
		}
	}
	return out
}

func (q *request) evidenceLog(t sshTarget, engine, id string) object {
	out := object{"containerId": id, "source": "容器日志", "at": now(), "error": "不可读"}
	if !dockerinventory.ContainerID.MatchString(id) {
		return out
	}
	item, e := q.runtimeLogInstance(t, "DOCKER", id)
	if e != nil || item.Engine != engine {
		return out
	}
	var cache runtimeLogCache
	rand.Read(cache.key[:])
	before, patterns, e := cache.scope(q, t, item, 20)
	if e != nil {
		return out
	}
	lines, e := q.readRuntimeLog(t, item, 20, patterns)
	if e != nil {
		return out
	}
	after, _, e := cache.scope(q, t, item, 20)
	if e != nil || before != after {
		return out
	}
	delete(out, "error")
	out["matches"] = nearbyEvidence(lines)
	return out
}

func collectEvidenceLayers(ctx context.Context, c *client.Client, engine, focus string, targets []object) (object, error) {
	check := func() error {
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil || engine == "" || info.Info.ID != engine {
			return reject(409, "引擎身份变化")
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	list, err := c.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	if du, e := c.DiskUsage(ctx, client.DiskUsageOptions{Images: true, Verbose: true}); e == nil {
		for _, im := range du.Images.Items {
			if im.SharedSize >= 0 {
				sizes[im.ID] = im.SharedSize
			}
		}
	}
	slices.SortStableFunc(list.Items, func(a, b image.Summary) int { return focusOrder(a.ID, b.ID, focus) })
	complete := len(list.Items) <= 24
	images := []object{}
	refs := map[string][]string{}
	order := []string{}
	for _, im := range list.Items[:min(len(list.Items), 24)] {
		row := object{"id": im.ID, "tags": append([]string{}, im.RepoTags[:min(20, len(im.RepoTags))]...), "bytes": nil, "sharedBytes": nil, "layers": nil}
		images = append(images, row)
		if im.Size >= 0 {
			row["bytes"] = im.Size
		}
		if size, ok := sizes[im.ID]; ok {
			row["sharedBytes"] = size
		}
		if !dockerinventory.ImageID.MatchString(im.ID) {
			complete = false
			continue
		}
		got, e := c.ImageInspect(ctx, im.ID)
		layers := got.RootFS.Layers
		if e != nil || got.ID != im.ID || layers == nil || len(layers) > 256 || slices.ContainsFunc(layers, func(id string) bool { return !dockerinventory.ImageID.MatchString(id) }) {
			complete = false
			continue
		}
		row["layers"] = layers
		for _, id := range layers {
			if len(refs[id]) == 0 {
				order = append(order, id)
			}
			if !slices.Contains(refs[id], im.ID) {
				refs[id] = append(refs[id], im.ID)
			}
		}
	}
	shared := []object{}
	for _, id := range order {
		if len(refs[id]) > 1 {
			shared = append(shared, object{"layer": id, "images": refs[id]})
		}
	}
	restarts := object{}
	for _, target := range targets[:min(len(targets), 16)] {
		id := field(target, "id")
		if !dockerinventory.ContainerID.MatchString(id) {
			continue
		}
		restarts[id] = nil
		got, e := c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if e == nil && got.Container.ID == id && got.Container.RestartCount >= 0 {
			restarts[id] = got.Container.RestartCount
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	return object{"engine": engine, "observedAt": now(), "images": images, "sharedLayers": shared, "complete": complete, "restarts": restarts}, nil
}
