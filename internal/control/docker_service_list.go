package control

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"io"
	"net/http"
	"time"
)

type serviceSection struct {
	Items  []any    `json:"items"`
	Errors []object `json:"errors"`
}

func unavailableSection(kind, msg string) serviceSection {
	return serviceSection{[]any{}, []object{{"type": kind, "message": msg}}}
}
func (q *request) systemdSection(id string) serviceSection {
	failure := unavailableSection("SYSTEMD", "无法获取 systemd 清单")
	upstream := q.api.SharedGraph
	if upstream == nil || upstream.Origin == nil {
		return failure
	}
	ctx, stop := context.WithTimeout(q.Context(), 20*time.Second)
	defer stop()
	url := upstream.Origin.JoinPath(prefix, "servers", id, "runtime-services")
	url.RawQuery = "type=SYSTEMD"
	req, e := http.NewRequestWithContext(ctx, "GET", url.String(), nil)
	if e != nil {
		return failure
	}
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return failure
	}
	defer res.Body.Close()
	var envelope struct{ Data *serviceSection }
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&envelope) != nil || envelope.Data == nil {
		return failure
	}
	return *envelope.Data
}
func (q *request) dockerSection() (serviceSection, error) {
	t, e := q.dockerTarget()
	if e != nil {
		return serviceSection{}, e
	}
	var rows []dockerinventory.Instance
	e = q.readDocker(t, func(ctx context.Context, d *dockerReader) error {
		var err error
		rows, err = d.Containers(ctx)
		return err
	})
	if err := q.verifyDocker(t); err != nil {
		return serviceSection{}, err
	}
	if e != nil {
		return unavailableSection("DOCKER", "无法读取 Docker 清单，请检查 Socket、转发和权限"), nil
	}
	if e = q.linkContainers(t.ID, rows); e != nil {
		return serviceSection{}, e
	}
	section := serviceSection{Items: make([]any, 0, len(rows)), Errors: []object{}}
	for _, row := range rows {
		section.Items = append(section.Items, row)
	}
	return section, nil
}
func (q *request) runtimeInventory() (any, error) {
	kind := q.URL.Query().Get("type")
	if kind == "SYSTEMD" {
		if q.api.SharedGraph == nil {
			return nil, reject(503, "systemd 清单暂不可用")
		}
		return graphInvocation{}, nil
	}
	if kind != "" && kind != "DOCKER" {
		return nil, reject(400, "服务类型无效")
	}
	id := chi.URLParam(q.Request, "id")
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "服务器 ID 无效")
	}
	if _, e := q.server(id); e != nil {
		return nil, e
	}
	var systemd chan serviceSection
	if kind == "" {
		systemd = make(chan serviceSection, 1)
		go func() { systemd <- q.systemdSection(id) }()
	}
	section, e := q.dockerSection()
	if e != nil {
		if systemd == nil {
			return nil, e
		}
		msg := "无法读取 Docker 清单"
		var p *problem
		if errors.As(e, &p) {
			msg = p.message
		}
		section = unavailableSection("DOCKER", msg)
	}
	if systemd != nil {
		select {
		case other := <-systemd:
			section.Items = append(section.Items, other.Items...)
			section.Errors = append(section.Errors, other.Errors...)
		case <-q.Context().Done():
			return nil, q.Context().Err()
		}
	}
	return object{"items": section.Items, "errors": section.Errors, "observedAt": now()}, nil
}
