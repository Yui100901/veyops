package control

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"
)

type fleetPreview struct {
	Kind           string   `json:"kind"`
	Servers        []string `json:"servers"`
	Refs           []string `json:"refs"`
	Platform       string   `json:"platform"`
	Prefix         string   `json:"prefix"`
	Replace        bool     `json:"replace"`
	Separate       bool     `json:"separate"`
	SourceRegistry string   `json:"sourceRegistry,omitempty"`
	TargetRegistry string   `json:"targetRegistry,omitempty"`
}

var fleetPlatform = regexp.MustCompile("^linux/(amd64|arm64|arm|386|ppc64le|s390x|riscv64)(/v[0-9]+([.][0-9]+)*)?$")

func parseFleetPreview(b object) (fleetPreview, error) {
	var p fleetPreview
	invalid := reject(400, "请核对操作类型、服务器、镜像标签及平台")
	if json.Unmarshal([]byte(encode(b)), &p) != nil || !slices.Contains([]string{"SYNC", "EXPORT", "CLEAN"}, p.Kind) ||
		len(p.Servers) < 1 || len(p.Servers) > 20 || p.Refs == nil || len(p.Refs) > 40 || p.Kind != "CLEAN" && len(p.Refs) == 0 ||
		!fleetPlatform.MatchString(p.Platform) || len(p.Platform) > 48 || len(p.Prefix) > 100 || b["prefix"] == nil || b["replace"] == nil || b["separate"] == nil {
		return p, invalid
	}
	for _, id := range p.Servers {
		if uuid.Validate(id) != nil {
			return p, invalid
		}
	}
	slices.Sort(p.Servers)
	if len(slices.Compact(slices.Clone(p.Servers))) != len(p.Servers) {
		return p, invalid
	}
	if p.Kind == "SYNC" {
		if uuid.Validate(p.SourceRegistry) != nil || p.TargetRegistry != "" && uuid.Validate(p.TargetRegistry) != nil {
			return p, reject(400, "请选择有效的镜像仓库")
		}
		if p.TargetRegistry != "" && len(p.Servers) != 1 {
			return p, reject(400, "推送同一仓库只需选择一台中转服务器")
		}
		if p.Prefix != "" && !registryapi.ValidName(p.Prefix, false) {
			return p, reject(400, "目标命名前缀无效")
		}
	} else {
		p.SourceRegistry = ""
		p.TargetRegistry = ""
	}
	for i, ref := range p.Refs {
		ref = strings.TrimSpace(ref)
		if !validText(ref, 1, 512) {
			return p, invalid
		}
		if p.Kind == "SYNC" {
			repo, tag, ok := strings.Cut(ref, ":")
			if !ok || !registryapi.ValidName(repo, false) || !registryapi.ValidName(tag, true) || len(ref) > 250 || len(p.destination(repo)) > 250 {
				return p, reject(400, "请填写带标签的仓库路径，如 team/api:v1")
			}
		} else if _, e := imageNamed(ref, true); e != nil {
			return p, e
		}
		p.Refs[i] = ref
	}
	p.Refs = distinct(p.Refs)
	return p, nil
}

func (p fleetPreview) destination(repo string) string {
	if p.Prefix != "" {
		return p.Prefix + "/" + repo
	}
	return repo
}

type fleetCandidate struct {
	name, kind, status, message string
	value                       any
}

func fleetBlocked(name, kind string, err error) fleetCandidate {
	msg := "无法完成预检，请检查连接、资源和权限"
	var failure imageConflict
	if errors.As(err, &failure) {
		msg = string(failure)
	}
	return fleetCandidate{name, kind, "BLOCKED", msg, nil}
}

func (p fleetPreview) scan(q *request, t sshTarget, reg fleetRegistries) []fleetCandidate {
	var rows []fleetCandidate
	ctx := q.Context()
	err := q.runtimeDocker(t, "无法核对 Docker 引擎", func(c *client.Client, engine string) error {
		switch p.Kind {
		case "CLEAN":
			resources, err := q.fleetInventory(ctx, c, engine, t)
			if err != nil {
				return err
			}
			for _, v := range resources {
				status, msg := "READY", "可勾选回收"
				if len(v.Refs) > 0 {
					status, msg = "PROTECTED", strings.Join(v.Refs, "、")
				}
				rows = append(rows, fleetCandidate{v.Name, v.Kind, status, msg, v})
			}
		case "EXPORT":
			groups := [][]string{p.Refs}
			if p.Separate {
				groups = nil
				for _, ref := range p.Refs {
					groups = append(groups, []string{ref})
				}
			}
			for _, group := range groups {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				plan, err := imagearchive.PlanSet(ctx, c, engine, group)
				name := strings.Join(group, "、")
				if err != nil {
					rows = append(rows, fleetBlocked(name, "set", imageConflict(imagearchive.FailureMessage(err))))
					continue
				}
				rows = append(rows, fleetCandidate{name, "set", "READY", "导出 gzip Docker-save", plan})
			}
		case "SYNC":
			for _, ref := range p.Refs {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				plan, msg, err := p.previewSync(q, c, engine, t.ID, ref, reg)
				if err != nil {
					rows = append(rows, fleetBlocked(ref, "sync", err))
					continue
				}
				rows = append(rows, fleetCandidate{ref, "sync", "READY", msg, plan})
			}
		}
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil || info.Info.ID != engine {
			return imageConflict("读取期间 Docker 引擎已变化")
		}
		return nil
	})
	if err != nil {
		return []fleetCandidate{fleetBlocked(t.Name, "host", err)}
	}
	return rows
}

func (q *request) previewFleet() (any, error) {
	// A mixed installation must plan with the inventory and format owned by its running Nest fleet worker.
	if q.api.SharedGraph != nil {
		return graphInvocation{q.raw}, nil
	}
	b, err := q.body("kind", "servers", "refs", "platform", "prefix", "replace", "separate", "sourceRegistry", "targetRegistry")
	if err != nil {
		return nil, err
	}
	p, err := parseFleetPreview(b)
	if err != nil {
		return nil, err
	}
	targets, err := q.sshTargets(p.Servers)
	if err != nil {
		return nil, err
	}
	reg, err := p.registries(q)
	if err != nil {
		return nil, err
	}
	// Remote work must never hold the single SQLite writer. Retain input
	// ordering even when servers complete in a different order.
	groups := make([][]fleetCandidate, len(targets))
	ctx, cancel := context.WithTimeout(q.Context(), 150*time.Second)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(3)
	for i, t := range targets {
		g.Go(func() error {
			r := *q
			r.Request = q.Request.WithContext(ctx)
			groups[i] = p.scan(&r, t, reg)
			return nil
		})
	}
	if err = g.Wait(); err != nil {
		return nil, err
	}
	count := 0
	for _, group := range groups {
		count += len(group)
	}
	if count > 5000 {
		return nil, reject(400, "候选超过 5000 项，请减少服务器数量")
	}
	id := uuid.NewString()
	_, err = q.write(operator, false, func(w *request) (any, error) {
		fresh, err := w.sshTargets(p.Servers)
		if err != nil {
			return nil, err
		}
		current, err := p.registries(w)
		if err != nil {
			return nil, err
		}
		if current.pins() != reg.pins() {
			return nil, reject(409, "仓库或凭据已变化，请重新预检")
		}
		at := now()
		if _, err = w.exec("delete from docker_fleet_batches where attempt=0 and expires_at<?", at); err != nil {
			return nil, err
		}
		if _, err = w.exec("insert into docker_fleet_batches(id,kind,actor,options,created_at,expires_at,attempt) values(?,?,?,?,?,?,0)", id, p.Kind, w.user.ID, encode(p), at, at+600000); err != nil {
			return nil, err
		}
		for i, t := range targets {
			endpoint := fleetEndpoint(t)
			if endpoint != fleetEndpoint(fresh[i]) {
				return nil, reject(409, "目标服务器或凭据已变化，请重新预检")
			}
			for chunk := range slices.Chunk(groups[i], 40) {
				var args []any
				for _, row := range chunk {
					plan := encode(object{"endpoint": endpoint, "value": row.value, "registryPins": reg.pins()})
					args = append(args, uuid.NewString(), id, t.ID, row.name, row.kind, plan, row.status, row.message, at)
				}
				values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,0,?),", len(chunk)), ",")
				if _, err = w.exec("insert into docker_fleet_items(id,batch_id,server_id,name,item_kind,plan,status,message,attempt,observed_at) values "+values, args...); err != nil {
					return nil, err
				}
			}
		}
		return nil, w.audit("docker.fleet.preview", "docker-fleet", id, object{"kind": p.Kind, "servers": p.Servers, "count": count})
	})
	if err != nil {
		return nil, err
	}
	return q.readFleetBatch(id)
}
