package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Yui100901/veyops/internal/addressprobe"
	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/devicesocket"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/mqttlink"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type API struct {
	Plan              *modules.Plan
	moduleOwner       failureOwner
	ServiceClosing    <-chan struct{}
	chatSlots         chan struct{}
	packageTickets    packageTickets
	WakeWorker        func()
	NodeActionReady   func() bool
	probeAddress      func(context.Context, string) addressprobe.Result
	directoryScans    mountGate
	RegistryTransport http.RoundTripper
	archiveSlots      chan struct{}
	SharedGraph       *SharedPlanGraph
	MixedAppTransfers bool
	MixedAgentTasks   bool
	GraphRunner       *graphadvance.Runner
	Connections       *transport.Limits
	Vault             *secrets.Vault
	Database          *store.Store
	Secure            bool
	creatingBackup    atomic.Bool
	gate              loginGate
	sockets           devicesocket.Hub
	socketHandshakes  chan struct{}
	socketListening   atomic.Bool
	SetDeviceListener func(bool) error
	mqtt              mqttlink.Manager
	protocols         device.Registry
	gateway           gatewayClient
	deviceGate        loginGate
	logWindows        logSubscriptions
	doctors           doctorGroup
	imageReports      imageReportCache
	hashSlots         chan struct{}
	refSlots          chan struct{}
	probeSlots        chan struct{}
}

func New(db *store.Store, secure bool) *API {
	a := &API{protocols: registeredProtocols(), chatSlots: make(chan struct{}, 8), probeAddress: addressprobe.Check, archiveSlots: make(chan struct{}, 2), Connections: &transport.Limits{}, Database: db, Secure: secure, hashSlots: make(chan struct{}, 4), refSlots: make(chan struct{}, 4), probeSlots: make(chan struct{}, 4)}
	a.registerMQTT()
	a.registerWSS()
	return a
}

type problem struct {
	status     int
	message    string
	details    object
	hookCode   string
	planIssue  object
	references []object
}

func (e *problem) Error() string        { return e.message }
func reject(code int, msg string) error { return &problem{status: code, message: msg} }

type object = map[string]any

const prefix = "/api/v1/"

type request struct {
	*http.Request
	api                 *API
	user                User
	token               string
	tx                  *sql.Tx
	cookie              *http.Cookie
	enqueuedTask        bool
	grant               *projectGrant
	grantSource         string
	resourceRoute       bool
	approvedEnvironment string
	agentProbe          *agentHostProbe
	sshGuard            func() error
	raw                 []byte
}
type action func(*request) (any, error)
type policy int

const (
	public policy = iota
	signed
	unrestrictedPassword
	operator
	admin
)

// Select only public properties, preserving an omitted field versus a JSON null.
func selectFields(source object, keys ...string) object {
	out := object{}
	for _, key := range keys {
		if value, ok := source[key]; ok {
			out[key] = value
		}
	}
	return out
}

// Recheck the session and read all parts of a response at one point in time.
// PostgreSQL's default READ COMMITTED gives each statement a new snapshot.
func signedSnapshot(f action) action { return readSnapshot(signed, f) }

func readSnapshot(permission policy, f action) action {
	return func(q *request) (any, error) {
		opts := &sql.TxOptions{ReadOnly: true}
		if q.api.Database.Dialect == "postgres" {
			opts.Isolation = sql.LevelRepeatableRead
		}
		tx, err := q.api.Database.BeginTx(q.Context(), opts)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		snapshot := *q
		snapshot.tx = tx
		if err := snapshot.authorize(permission, false); err != nil {
			return nil, err
		}
		return f(&snapshot)
	}
}

func (a *API) route(r chi.Router, method, path string, status int, permission policy, f action) {
	a.register(r, method, path, status, permission, true, f)
}
func (a *API) direct(r chi.Router, method, path string, status int, permission policy, f action) {
	a.register(r, method, path, status, permission, false, f)
}
func (a *API) register(r chi.Router, method, path string, status int, permission policy, transactional bool, f action) {
	r.MethodFunc(method, prefix+path, func(w http.ResponseWriter, h *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		q := &request{Request: h, api: a}
		if c, e := h.Cookie("veyops_session"); e == nil {
			q.token = c.Value
		}
		data, err := a.handle(q, w, method, path, permission, transactional, f)
		if err != nil {
			var p *problem
			if !errors.As(err, &p) {
				p = &problem{status: 500, message: "服务器内部错误，请检查服务日志"}
			}
			q.auditNodeDenial(method, path, p.status)
			w.WriteHeader(p.status)
			body := object{"code": "HTTP_" + strconv.Itoa(p.status), "message": p.message}
			if len(p.references) > 0 {
				body["references"] = p.references
			}
			if p.planIssue != nil {
				body["planIssue"] = p.planIssue
			}
			if p.details != nil {
				body["details"] = p.details
			}
			_ = json.NewEncoder(w).Encode(object{"error": body})
			return
		}
		if preview, ok := data.(previewJob); ok {
			preview.serve(w)
			return
		}
		if graph, ok := data.(graphInvocation); ok {
			graph.serve(w, q)
			return
		}
		if file, ok := data.(interface{ send(http.ResponseWriter) }); ok {
			file.send(w)
			return
		}
		if q.cookie != nil {
			http.SetCookie(w, q.cookie)
		}
		if status == http.StatusNoContent {
			w.Header().Del("Content-Type")
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(object{"data": data})
	})
}
func (a *API) handle(q *request, w http.ResponseWriter, method, path string, permission policy, transactional bool, f action) (any, error) {
	// Use the registered route, never a URL supplied by a client. Streams and
	// any new endpoint outside this list remain unavailable to scoped users.
	q.resourceRoute = allowsResourceScope(method, path)
	write := method != "GET"
	if write && permission == public && strings.HasPrefix(path, "node") && !a.deviceGate.admitLimit(q.RemoteAddr, 1200) {
		return nil, reject(429, "设备请求过于频繁")
	}
	if write {
		if q.Header.Get("Sec-Fetch-Site") == "cross-site" {
			return nil, reject(403, "不允许跨站请求")
		}
		if origin := q.Header.Get("Origin"); origin != "" {
			u, e := url.Parse(origin)
			if e != nil || u.Host == "" || u.User != nil || u.Host != q.Host {
				return nil, reject(403, "不允许跨站请求")
			}
		}
	}
	if permission != public {
		if err := q.authorize(permission, false); err != nil {
			return nil, err
		}
	}
	if err := q.workspaceRoute(method, path); err != nil {
		return nil, err
	}
	if write && (path == packagePreviewPath || path == imagePreviewPath || path == appImportPath || path == dmImportPath) {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
		defer rc.SetReadDeadline(time.Time{})
		limit := int64(packageLimit + (2 << 20))
		if path == imagePreviewPath {
			limit = imageUploadLimit
		}
		q.Body = http.MaxBytesReader(w, q.Body, limit)
		return f(q)
	}
	if write {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(15 * time.Second))
		limit := int64(100 << 10)
		if strings.HasPrefix(path, "graph-webhooks/") {
			limit = 1 << 20
		}
		if path == "config-files/previews" || path == "commands/execute" || path == scenePath || path == scenePath+"/preview" {
			limit = 2 << 20
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, q.Body, limit))
		_ = rc.SetReadDeadline(time.Time{})
		if e != nil {
			var large *http.MaxBytesError
			if errors.As(e, &large) {
				return nil, reject(413, "请求正文过大")
			}
			return nil, reject(400, "无效正文")
		}
		q.raw = b
	}
	if write && a.Plan != nil && path != "modules/apply" {
		defer a.Plan.Admit()()
		if !a.Plan.Route(method, prefix+path) {
			return nil, reject(404, "模块未启用")
		}
	}
	if !write || permission == public || !transactional {
		return f(q)
	}
	return q.write(permission, strings.HasPrefix(path, "users/"), f)
}
func (q *request) write(p policy, adminLock bool, f action) (any, error) {
	return q.jobTransaction(func() (any, error) {
		if adminLock {
			if err := q.lock("auth:user-management-lock"); err != nil {
				return nil, err
			}
		}
		if err := q.authorize(p, true); err != nil {
			return nil, err
		}
		return f(q)
	})
}
func (q *request) bind(query string) string {
	if q.api.Database.Dialect != "postgres" {
		return query
	}
	parts := strings.Split(query, "?")
	var b strings.Builder
	b.WriteString(parts[0])
	for i, part := range parts[1:] {
		fmt.Fprintf(&b, "$%d", i+1)
		b.WriteString(part)
	}
	return b.String()
}

type connection interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (q *request) db() connection {
	if q.tx != nil {
		return q.tx
	}
	return q.api.Database.DB
}
func (q *request) exec(s string, args ...any) (sql.Result, error) {
	return q.db().ExecContext(q.Context(), q.bind(s), args...)
}
func (q *request) row(s string, args ...any) *sql.Row {
	return q.db().QueryRowContext(q.Context(), q.bind(s), args...)
}
func (q *request) rows(s string, args ...any) ([]object, error) {
	rows, err := q.db().QueryContext(q.Context(), q.bind(s), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	items := []object{}
	for rows.Next() {
		values := make([]any, len(cols))
		refs := make([]any, len(cols))
		for i := range cols {
			refs[i] = &values[i]
		}
		if err = rows.Scan(refs...); err != nil {
			return nil, err
		}
		item := object{}
		for i, k := range cols {
			v := values[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			item[k] = v
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
func (q *request) lock(key string) error {
	_, e := q.exec("insert into system_settings(key,value_json,updated_at) values(?,'{}',?) on conflict(key) do update set updated_at=excluded.updated_at", key, now())
	return e
}
func now() int64 { return time.Now().UnixMilli() }
func (q *request) audit(action, kind string, id any, fields object) error {
	if fields == nil {
		fields = object{}
	}
	b, err := json.Marshal(auditDetail(fields))
	if err != nil {
		return err
	}
	var actor any
	typ := "SYSTEM"
	if q.user.ID != "" {
		actor = q.user.ID
		typ = "USER"
	}
	_, err = q.exec("insert into audit_logs(id,actor_type,user_id,action,resource_type,resource_id,details_json,created_at) values(?,?,?,?,?,?,?,?)", uuid.NewString(), typ, actor, action, kind, id, string(b), now())
	return err
}
func (q *request) body(allowed ...string) (object, error) {
	b := q.raw
	if len(b) == 0 {
		return object{}, nil
	}
	var o object
	if json.Unmarshal(b, &o) != nil || o == nil {
		return nil, reject(400, "无效 JSON 对象")
	}
	for k := range o {
		if !slices.Contains(allowed, k) {
			return nil, reject(400, "property "+k+" should not exist")
		}
	}
	return o, nil
}
func field(o object, k string) string { v, _ := o[k].(string); return v }
func success() object                 { return object{"success": true} }
