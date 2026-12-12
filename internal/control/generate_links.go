package control

import (
	"context"
	"encoding/json"
	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"net"
	"strconv"
	"strings"
	"time"
)

func generateLinks(q *request) (any, error) {
	project := chi.URLParam(q.Request, "project")
	if err := q.project(project); err != nil {
		return nil, err
	}
	o, err := q.body("protocol", "port", "serverIds")
	if err != nil {
		return nil, err
	}
	var ids []string
	proto := field(o, "protocol")
	port, ok := o["port"].(float64)
	if !ok || port < 1 || port > 65535 || port != float64(int(port)) || (proto != "http" && proto != "https") || json.Unmarshal([]byte(encode(o["serverIds"])), &ids) != nil || len(ids) == 0 || len(ids) > 100 {
		return nil, reject(400, "请选择服务器、协议和有效端口")
	}
	for i, id := range ids {
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "服务器编号无效")
		}
		ids[i] = strings.ToLower(id)
	}
	if len(ids) != len(distinct(ids)) {
		return nil, reject(400, "服务器编号重复")
	}
	rows, err := q.rows("select id,name,host,is_active from servers where id in("+q.listParam()+")", encode(ids))
	if err != nil {
		return nil, err
	}
	hosts := map[string]object{}
	for _, r := range rows {
		hosts[field(r, "id")] = r
	}
	for _, id := range ids {
		if hosts[id] == nil || hosts[id]["is_active"] != int64(1) {
			return nil, reject(400, "所选服务器不存在或已停用")
		}
	}
	ctx, cancel := context.WithTimeout(q.Context(), 10*time.Second)
	defer cancel()
	jobs, ctx := errgroup.WithContext(ctx)
	jobs.SetLimit(8)
	out := make([]object, len(ids))
	for i, id := range ids {
		jobs.Go(func() error {
			host, name := strings.Trim(field(hosts[id], "host"), "[]"), field(hosts[id], "name")
			ip := net.ParseIP(host)
			if ip == nil {
				records, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil || len(records) == 0 {
					return reject(400, "无法解析服务器「"+name+"」的 IP 地址")
				}
				ip = records[0].IP
				for _, r := range records {
					if r.IP.To4() != nil {
						ip = r.IP
						break
					}
				}
			}
			suffix := " · " + strconv.Itoa(int(port))
			runes := []rune(name)
			name = string(runes[:min(len(runes), 100-len([]rune(suffix)))]) + suffix
			href := catalog.ResolveServiceAddress("", id, encode(object{"protocol": proto, "port": port}), ip.String())
			if href == "" {
				return reject(400, "服务器地址无效")
			}
			out[i] = object{"serverId": id, "name": name, "url": href}
			return nil
		})
	}
	if err = jobs.Wait(); err != nil {
		return nil, err
	}
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	return object{"addresses": out}, q.project(project)
}
