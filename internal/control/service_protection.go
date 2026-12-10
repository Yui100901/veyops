package control

import (
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const protectionPath = "projects/{project}/services/{service}/data-protection"

func (a *API) protectionRoutes(r chi.Router) {
	a.route(r, "GET", protectionPath, 200, signed, (*request).protectionDetail)
	a.route(r, "PUT", protectionPath, 200, admin, (*request).saveProtection)
	for _, kind := range []string{"copies", "jobs"} {
		a.route(r, "GET", protectionPath+"/"+kind, 200, signed, func(q *request) (any, error) { return q.protectionPage(kind) })
	}
}

func (q *request) protectionScope(lock bool) (string, string, error) {
	p, e := resourceParam(q, "project")
	if e != nil {
		return "", "", e
	}
	s, e := resourceParam(q, "service")
	if e != nil {
		return "", "", e
	}
	if lock {
		if _, e = q.exec("update services set updated_at=updated_at where id=? and project_id=?", s, p); e != nil {
			return "", "", e
		}
	}
	var one int
	e = q.row("select 1 from services s join projects p on p.id=s.project_id where s.id=? and p.id=? and p.id<>? and s.slug<>'_veyops_artifacts' and p.deleted_at is null and s.archived_at is null", s, p, systemProject).Scan(&one)
	if errors.Is(e, sql.ErrNoRows) {
		e = reject(404, "项目服务不存在或已归档")
	}
	return p, s, e
}

const protectionJobs = `select j.task_id as "taskId",j.kind,t.status,j.copy_id as "copyId",j.created_at as "createdAt",t.finished_at as "finishedAt",j.error_code as "errorCode",j.verified_database as "validationDatabase",j.validation_server_id as "validationServerId" from service_protection_jobs j join tasks t on t.id=j.task_id where j.service_id=?`
const protectionCopies = "select c.* from service_protection_copies c where c.service_id=?"

func (q *request) protectionList(kind, id string, limit, offset int, latest bool) ([]object, error) {
	query := protectionJobs
	if kind == "copies" {
		query = protectionCopies
		if latest {
			query += " and c.status='AVAILABLE' and exists(select 1 from tasks t where t.id=c.task_id and t.status='SUCCESS')"
		}
		query += " order by c.created_at desc,c.id desc"
	} else if latest {
		query += " and j.kind='VERIFY' and j.verified_at is not null and t.status='SUCCESS' order by j.verified_at desc,j.task_id desc"
	} else {
		query += " order by j.created_at desc,j.task_id desc"
	}
	rows, e := q.rows(query+" limit ? offset ?", id, limit, offset)
	if e != nil {
		return nil, e
	}
	if kind == "copies" {
		for i, r := range rows {
			p, e := parseObject(r["physical_json"])
			if e != nil {
				return nil, e
			}
			rows[i] = object{"id": r["id"], "taskId": r["task_id"], "createdAt": r["created_at"], "sourceServerId": r["source_server_id"], "sourceDatabase": r["source_database"], "storageServerId": r["storage_server_id"], "path": p["path"], "sha256": p["sha256"], "size": p["size"], "pinned": r["pinned"] == int64(1), "status": r["status"], "lastVerifiedAt": r["last_verified_at"]}
		}
	}
	return rows, nil
}
func (q *request) protectionPage(kind string) (any, error) {
	_, id, e := q.protectionScope(false)
	if e != nil {
		return nil, e
	}
	page := 1
	if v := q.URL.Query(); len(v) > 0 {
		if len(v) != 1 || len(v["page"]) != 1 {
			return nil, reject(400, "分页无效")
		}
		page, e = strconv.Atoi(v.Get("page"))
		if e != nil || page < 1 || page > 1000000 {
			return nil, reject(400, "分页无效")
		}
	}
	query := protectionCopies
	if kind == "jobs" {
		query = protectionJobs
	}
	var total int
	if e = q.row("select count(*) from ("+query+") as available", id).Scan(&total); e != nil {
		return nil, e
	}
	page = min(page, max(1, (total+24)/25))
	rows, e := q.protectionList(kind, id, 25, (page-1)*25, false)
	return object{"items": rows, "total": total, "page": page, "pageSize": 25}, e
}
func protectionView(c object, rev, next any, editable bool) object {
	endpoint := func(v any) any {
		if v == nil {
			return nil
		}
		m := obj(v)
		o := object{"serverId": at(m, "target", "id"), "port": m["port"], "database": m["database"]}
		if editable {
			o["credentialId"] = m["credentialId"]
		}
		return o
	}
	storage := obj(c["storage"])
	out := object{"source": endpoint(c["source"]), "storage": object{"serverId": at(storage, "target", "id"), "directory": storage["directory"]}, "validation": endpoint(c["validation"]), "check": nil, "cron": c["cron"], "timeZone": c["timeZone"], "retentionDays": c["retentionDays"], "revision": rev, "nextAt": next}
	if editable {
		out["check"] = c["check"]
	}
	return out
}
func (q *request) protectionDetail() (any, error) {
	_, id, e := q.protectionScope(false)
	if e != nil {
		return nil, e
	}
	r := object{"config": nil, "latestBackup": nil, "latestVerification": nil}
	configs, e := q.rows("select config_json,revision,next_at from service_protection_configs where service_id=?", id)
	if e != nil {
		return nil, e
	}
	if len(configs) > 0 {
		row := configs[0]
		c, e := parseObject(row["config_json"])
		if e != nil {
			return nil, e
		}
		r["config"] = protectionView(c, row["revision"], row["next_at"], q.user.Role == "ADMIN")
	}
	for _, s := range []struct{ list, key string }{{"copies", "latestBackup"}, {"jobs", "latestVerification"}} {
		rows, e := q.protectionList(s.list, id, 50, 0, false)
		if e != nil {
			return nil, e
		}
		r[s.list] = rows
		rows, e = q.protectionList(s.list, id, 1, 0, true)
		if e != nil {
			return nil, e
		}
		if len(rows) > 0 {
			r[s.key] = rows[0]
		}
	}
	return r, nil
}

var pgDBName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,62}$`)
var pgIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
var vaultPath = regexp.MustCompile(`^(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)+$`)

func (q *request) protectionHost(id string, automatic bool) (object, error) {
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "服务器 ID 无效")
	}
	rows, e := q.rows(`select s.id,s.name,s.host,s.port,s.username,s.host_key_fingerprint as "hostKeyFingerprint",c.id as "credentialId",c.nonce as "credentialNonce",s.automatic_execution_credential_nonce as approved from servers s join credentials c on c.id=s.credential_id where s.id=? and s.is_active=1 and c.status='ACTIVE' and c.type in ('SSH_KEY','SSH_PASSWORD')`, id)
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 || field(rows[0], "hostKeyFingerprint") == "" || automatic && rows[0]["approved"] != rows[0]["credentialNonce"] {
		return nil, reject(409, "服务器未授权、凭据不可用或主机指纹待确认")
	}
	delete(rows[0], "approved")
	return rows[0], nil
}
func (q *request) protectionEndpoint(v any, automatic bool) (object, error) {
	m := obj(v)
	if !known(m, "serverId", "port", "database", "credentialId") || !pgDBName.MatchString(field(m, "database")) || !inRange(m["port"], 1, 65535, true) {
		return nil, reject(400, "数据库端点无效")
	}
	t, e := q.protectionHost(field(m, "serverId"), automatic)
	if e != nil {
		return nil, e
	}
	var nonce string
	e = q.row("select nonce from credentials where id=? and type='USERNAME_PASSWORD' and status='ACTIVE'", field(m, "credentialId")).Scan(&nonce)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, reject(400, "请选择启用的数据库凭据")
	}
	if e != nil {
		return nil, e
	}
	return object{"target": t, "port": m["port"], "database": m["database"], "credentialId": m["credentialId"], "credentialNonce": nonce}, nil
}
func sameProtectionHost(x, y object) bool {
	return x["id"] == y["id"] || strings.EqualFold(strings.TrimSpace(field(x, "host")), strings.TrimSpace(field(y, "host"))) && x["port"] == y["port"]
}
func (q *request) saveProtection() (any, error) {
	b, e := q.body("expectedRevision", "source", "storage", "validation", "check", "cron", "timeZone", "retentionDays")
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	p, id, e := q.protectionScope(true)
	if e != nil {
		return nil, e
	}
	var rev int64
	e = q.row("select revision from service_protection_configs where service_id=?", id).Scan(&rev)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if !inRange(b["expectedRevision"], 0, 9007199254740991, true) || !inRange(b["retentionDays"], 1, 3650, true) {
		return nil, reject(400, "配置修订或保留天数无效")
	}
	if b["expectedRevision"] != float64(rev) {
		return nil, reject(409, "配置已更新，请刷新")
	}
	var busy bool
	if e = q.row("select exists(select 1 from service_protection_jobs j join tasks t on t.id=j.task_id where j.service_id=? and t.status in ('RUNNING','PENDING','CANCEL_REQUESTED'))", id).Scan(&busy); e != nil {
		return nil, e
	}
	if busy {
		return nil, reject(409, "数据保护任务结束后再修改配置")
	}
	zone := field(b, "timeZone")
	if _, e = time.LoadLocation(zone); e != nil || zone == "" || len(zone) > 100 {
		return nil, reject(400, "时区无效")
	}
	var next any
	cron := field(b, "cron")
	stamp := now()
	if b["cron"] != nil {
		if cron == "" || len(cron) > 128 {
			return nil, reject(400, "cron 无效")
		}
		n, e := (schedule.Timing{Type: "CRON", Cron: cron, TimeZone: zone}).Next(stamp, stamp)
		if e != nil {
			return nil, reject(400, "cron 无效")
		}
		next = n
	}
	src, e := q.protectionEndpoint(b["source"], false)
	if e != nil {
		return nil, e
	}
	storage := obj(b["storage"])
	path := field(storage, "directory")
	if !known(storage, "serverId", "directory") || len(path) > 1024 || !vaultPath.MatchString(path) {
		return nil, reject(400, "备份目录无效")
	}
	t, e := q.protectionHost(field(storage, "serverId"), false)
	if e != nil {
		return nil, e
	}
	var validation any
	if sameProtectionHost(obj(src["target"]), t) {
		return nil, reject(400, "备份须使用独立服务器")
	}
	if b["validation"] != nil {
		v, e := q.protectionEndpoint(b["validation"], false)
		if e != nil {
			return nil, e
		}
		if sameProtectionHost(obj(src["target"]), obj(v["target"])) {
			return nil, reject(400, "恢复演练须使用隔离服务器")
		}
		validation = v
	}
	if b["check"] != nil {
		v := obj(b["check"])
		val, ok := v["value"].(string)
		if validation == nil || !known(v, "schema", "table", "column", "value") || !pgIdentifier.MatchString(field(v, "schema")) || !pgIdentifier.MatchString(field(v, "table")) || (v["column"] != nil) != (v["value"] != nil) || v["column"] != nil && (!pgIdentifier.MatchString(field(v, "column")) || !ok || utf8.RuneCountInString(val) > 256) {
			return nil, reject(400, "验证标记无效")
		}
	}
	if cron != "" {
		for _, host := range []object{obj(src["target"]), t} {
			if _, e = q.protectionHost(field(host, "id"), true); e != nil {
				return nil, e
			}
		}
	}
	c := object{"source": src, "storage": object{"target": t, "directory": path}, "validation": validation, "check": b["check"], "cron": b["cron"], "timeZone": zone, "retentionDays": b["retentionDays"]}
	_, e = q.exec("insert into service_protection_configs(service_id,project_id,config_json,owner_id,next_at,revision,cleanup_at,updated_at) values(?,?,?,?,?,?,?,?) on conflict(service_id) do update set config_json=excluded.config_json,owner_id=excluded.owner_id,next_at=excluded.next_at,revision=excluded.revision,cleanup_at=excluded.cleanup_at,updated_at=excluded.updated_at", id, p, encode(c), q.user.ID, next, rev+1, stamp, stamp)
	if e != nil {
		return nil, e
	}
	return protectionView(c, rev+1, next, true), q.audit("service-protection.configure", "service", id, object{"revision": rev + 1, "sourceServerId": at(src, "target", "id"), "storageServerId": t["id"], "validationServerId": at(validation, "target", "id")})
}
