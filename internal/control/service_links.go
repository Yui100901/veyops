package control

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/google/uuid"
	"golang.org/x/net/idna"
)

func absoluteServiceURL(value string) string {
	if len(value) > 2048 || strings.Contains(value, "\\") || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	h, e := idna.Lookup.ToASCII(u.Hostname())
	if e == nil {
		u.Host = strings.Replace(u.Host, u.Hostname(), strings.ToLower(h), 1)
	} else if !strings.Contains(u.Hostname(), ":") {
		return ""
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n > 65535 {
			return ""
		}
		if u.Scheme == "https" && p == "443" || u.Scheme == "http" && p == "80" {
			u.Host = strings.TrimSuffix(u.Host, ":"+p)
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}
func addressIssue(i int, k, msg string) error {
	return &problem{status: 400, message: "请检查服务访问地址", details: object{"fieldErrors": []object{{"path": []any{"addresses", i, k}, "code": "ADDRESS_" + strings.ToUpper(k), "message": msg}}}}
}
func (q *request) serviceLinks(service string, input any, change bool) ([]object, []string, error) {
	old, e := q.rows("select a.id,a.name,a.url,a.binding_json,a.binding_server_id,h.host from service_addresses a left join servers h on h.id=a.binding_server_id where a.service_id=? order by a.position", service)
	if e != nil {
		return nil, nil, e
	}
	links := []object{}
	removed := []string{}
	owned := map[string]object{}
	for _, r := range old {
		owned[field(r, "id")] = r
		if !change {
			link := object{"id": r["id"], "name": r["name"], "url": catalog.ResolveServiceAddress(field(r, "url"), field(r, "binding_server_id"), field(r, "binding_json"), field(r, "host"))}
			if r["binding_json"] != nil && r["binding_server_id"] != nil {
				var b object
				if e = json.Unmarshal([]byte(field(r, "binding_json")), &b); e != nil {
					return nil, nil, e
				}
				b["serverId"] = r["binding_server_id"]
				link["binding"] = b
			}
			links = append(links, link)
		}
	}
	if !change {
		return links, removed, nil
	}
	rows, ok := input.([]any)
	if !ok || len(rows) > 100 {
		return nil, nil, reject(400, "最多可保存 100 条访问地址")
	}
	seen := map[string]bool{}
	for i, v := range rows {
		r, ok := v.(map[string]any)
		if !ok {
			return nil, nil, addressIssue(i, "row", "请输入访问地址")
		}
		id := strings.ToLower(field(r, "id"))
		if _, has := r["id"]; has {
			if owned[id] == nil || seen[id] {
				return nil, nil, addressIssue(i, "id", "地址重复或不属于当前服务")
			}
		} else {
			id = uuid.NewString()
		}
		name := strings.TrimSpace(field(r, "name"))
		if !validText(name, 1, 100) {
			return nil, nil, addressIssue(i, "name", "请输入地址名称")
		}
		link := object{"id": id, "name": name}
		if raw, has := r["binding"]; has {
			binding, ok := raw.(map[string]any)
			if !ok {
				return nil, nil, addressIssue(i, "binding", "绑定参数无效")
			}
			b := object{}
			for _, k := range []string{"serverId", "protocol", "port", "host", "externalPort", "path"} {
				if v, ok := binding[k]; ok {
					b[k] = v
				}
			}
			sid := strings.ToLower(field(b, "serverId"))
			b["serverId"] = sid
			hosts, e := q.rows("select host,is_active from servers where id=?", sid)
			if e != nil {
				return nil, nil, e
			}
			if len(hosts) == 0 || hosts[0]["is_active"] != int64(1) && owned[id]["binding_server_id"] != sid {
				return nil, nil, addressIssue(i, "binding", "所选服务器无效")
			}
			href := catalog.ResolveServiceAddress("", sid, encode(b), field(hosts[0], "host"))
			if href == "" {
				return nil, nil, addressIssue(i, "binding", "地址绑定无效")
			}
			link["url"] = href
			link["binding"] = b
		} else {
			href := absoluteServiceURL(field(r, "url"))
			if href == "" {
				return nil, nil, addressIssue(i, "url", "请输入不含凭据的完整 HTTP(S) 地址")
			}
			link["url"] = href
		}
		links = append(links, link)
		seen[id] = true
	}
	for _, r := range old {
		if !seen[field(r, "id")] {
			removed = append(removed, field(r, "id"))
		}
	}
	if len(removed) > 0 {
		if _, e = q.exec("delete from service_addresses where service_id=? and id in("+q.listParam()+")", service, encode(removed)); e != nil {
			return nil, nil, e
		}
	}
	if _, e = q.exec("update service_addresses set position=position+? where service_id=?", len(rows)+len(old), service); e != nil {
		return nil, nil, e
	}
	for i, link := range links {
		id := field(link, "id")
		var sid, raw any
		if b, ok := link["binding"].(map[string]any); ok {
			sid = b["serverId"]
			raw = encode(b)
		}
		if prev := owned[id]; prev != nil {
			oldJSON := object{}
			if prev["binding_json"] != nil {
				if e = json.Unmarshal([]byte(field(prev, "binding_json")), &oldJSON); e != nil {
					return nil, nil, e
				}
			}
			if prev["binding_server_id"] != sid || catalog.ResolveServiceAddress(field(prev, "url"), field(prev, "binding_server_id"), field(prev, "binding_json"), field(prev, "host")) != link["url"] || raw != nil && encode(oldJSON) != raw {
				if _, e = q.exec("update address_probes set revision=revision+1,current_json=null,next_at=0,lease=null,lease_until=0 where address_id=?", id); e != nil {
					return nil, nil, e
				}
			}
			_, e = q.exec("update service_addresses set name=?,url=?,binding_server_id=?,binding_json=?,position=? where service_id=? and id=?", link["name"], link["url"], sid, raw, i, service, id)
		} else {
			_, e = q.exec("insert into service_addresses(id,service_id,name,url,binding_server_id,binding_json,position) values(?,?,?,?,?,?,?)", id, service, link["name"], link["url"], sid, raw, i)
		}
		if e != nil {
			return nil, nil, e
		}
	}
	return links, removed, nil
}
