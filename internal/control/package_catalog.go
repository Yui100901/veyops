package control

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

func (q *request) packageList() (any, error) {
	return q.rows("select id,name,bytes,signature,created_at from docker_app_packages order by created_at desc,id limit 100")
}
func (q *request) packageDetail() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	rows, err := q.rows("select id,name,bytes,signature,summary_json from docker_app_packages where id=?", id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "应用备份包不存在")
	}
	r := rows[0]
	summary := json.RawMessage(field(r, "summary_json"))
	if !json.Valid(summary) {
		return nil, errors.New("invalid package summary")
	}
	delete(r, "summary_json")
	r["summary"] = summary
	return r, nil
}
func (q *request) packageCompose() (any, error) {
	detail, err := q.packageDetail()
	if err != nil {
		return nil, err
	}
	var summary struct {
		Containers []struct {
			Name, Image string
			Ports       []struct{ Port, Host, IP string }
			Mounts      []struct {
				Kind, Source, Target string
				RW                   bool
			}
		}
		Volumes []struct{ Name string }
	}
	if err = json.Unmarshal(detail.(object)["summary"].(json.RawMessage), &summary); err != nil {
		return nil, err
	}
	services, volumes := object{}, object{}
	for _, c := range summary.Containers {
		ports := []object{}
		for _, p := range c.Ports {
			target, protocol, ok := strings.Cut(p.Port, "/")
			number, err := strconv.Atoi(target)
			if !ok || err != nil {
				return nil, reject(409, "备份包端口无效")
			}
			port := object{"target": number, "published": p.Host, "protocol": protocol}
			if p.IP != "" {
				port["host_ip"] = p.IP
			}
			ports = append(ports, port)
		}
		mounts := []object{}
		for _, m := range c.Mounts {
			mount := object{"target": m.Target, "read_only": !m.RW}
			switch m.Kind {
			case "tmpfs":
				mount["type"] = "tmpfs"
			case "bind":
				mount["type"], mount["source"] = "bind", "REQUIRES_TARGET_MAPPING"
			default:
				mount["type"], mount["source"] = "volume", m.Source
			}
			mounts = append(mounts, mount)
		}
		services[c.Name] = object{"image": c.Image, "ports": ports, "volumes": mounts}
	}
	for _, v := range summary.Volumes {
		volumes[v.Name] = object{"external": true}
	}
	text, err := json.MarshalIndent(object{"services": services, "volumes": volumes}, "", "  ")
	return object{"text": string(text)}, err
}
