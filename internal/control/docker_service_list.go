package control

import (
	"context"
	"errors"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net"
	"strconv"
	"time"
)

type serviceSection struct {
	Items  []any    `json:"items"`
	Errors []object `json:"errors"`
}

func unavailableSection(kind, msg string) serviceSection {
	return serviceSection{[]any{}, []object{{"type": kind, "message": msg}}}
}
func (q *request) systemdSection() serviceSection {
	failure := unavailableSection("SYSTEMD", "无法获取 systemd 清单")
	t, e := q.dockerTarget()
	if e != nil {
		return failure
	}
	units, e := q.systemdUnits(t)
	if e != nil || q.verifyDocker(t) != nil || q.linkRuntimeInstances(t.ID, "SYSTEMD", units) != nil {
		return failure
	}
	attachRuntimeBindings(t, units)
	result := serviceSection{Items: []any{}, Errors: []object{}}
	for _, u := range units {
		result.Items = append(result.Items, object{"id": u.ID, "name": u.Name, "type": u.Type, "image": nil, "status": u.Status, "active": u.Active, "detail": u.Detail, "associations": u.Associations})
	}
	return result
}
func (q *request) systemdUnits(t sshTarget) ([]dockerinventory.Instance, error) {
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return nil, e
	}
	defer release()
	var units []dockerinventory.Instance
	e = q.withDockerSSH(ctx, t, func(c *transport.SSHClient) error {
		var complete bool
		units, complete = readSystemdInventory(c)
		if !complete {
			return errors.New("incomplete systemd inventory")
		}
		return nil
	})
	return units, e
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
	if e = q.linkRuntimeInstances(t.ID, "DOCKER", rows); e != nil {
		return serviceSection{}, e
	}
	attachRuntimeBindings(t, rows)
	section := serviceSection{Items: make([]any, 0, len(rows)), Errors: []object{}}
	for _, row := range rows {
		section.Items = append(section.Items, row)
	}
	return section, nil
}
func (q *request) runtimeInventory() (any, error) {
	kind := q.URL.Query().Get("type")
	if kind != "" && kind != "DOCKER" && kind != "SYSTEMD" {
		return nil, reject(400, "服务类型无效")
	}
	id := chi.URLParam(q.Request, "id")
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "服务器 ID 无效")
	}
	if _, e := q.server(id); e != nil {
		return nil, e
	}
	if kind == "SYSTEMD" {
		section := q.systemdSection()
		return object{"items": section.Items, "errors": section.Errors, "observedAt": now()}, nil
	}
	var systemd chan serviceSection
	if kind == "" {
		systemd = make(chan serviceSection, 1)
		go func() { systemd <- q.systemdSection() }()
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
