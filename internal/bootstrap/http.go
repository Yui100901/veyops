package bootstrap

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/Yui100901/veyops/internal/contract"
	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var Version = "1.0.0"

const prefix = "/api/v1/"

var routes = map[string]string{"project-catalog": "project-catalog", "portal": "portal", "service-portal": "service-portal", "service-portal/options": "service-portal/options", "search": "search"}

func send(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, code int, msg string) {
	send(w, code, contract.ErrorEnvelope{Error: contract.ErrorInfo{Code: "HTTP_" + strconv.Itoa(code), Message: msg}})
}
func proxy(target *url.URL) http.Handler {
	return &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Host = p.In.Host
		p.SetXForwarded()
		for _, k := range []string{"X-User-Id", "X-Role", "X-Veyops-User", "X-Real-Ip"} {
			p.Out.Header.Del(k)
		}
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) { fail(w, 502, "原服务暂时不可用") }}
}
func New(db *store.Store, target *url.URL, enabled map[string]bool, web fs.FS) http.Handler {
	return newRouter(db, target, enabled, web, nil)
}
func newRouter(db *store.Store, target *url.URL, enabled map[string]bool, web fs.FS, mount func(chi.Router), plans ...*modules.Plan) http.Handler {
	var plan *modules.Plan
	if len(plans) > 0 {
		plan = plans[0]
	}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			next.ServeHTTP(w, r)
		})
	})
	if mount != nil {
		mount(router)
	}
	var upstream http.Handler
	if target != nil {
		upstream = proxy(target)
	}
	router.Get(prefix+"health", func(w http.ResponseWriter, r *http.Request) {
		send(w, 200, contract.HealthEnvelope{Data: contract.Health{Status: "ok", Version: Version}})
	})
	for route := range routes {
		if enabled[route] {
			router.Get(prefix+route, func(w http.ResponseWriter, r *http.Request) {
				if !plan.Route("GET", prefix+route) {
					fail(w, 404, "模块未启用")
					return
				}
				read(w, r, db, route, plan)
			})
		}
	}
	fallback := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			if upstream == nil {
				fail(w, http.StatusNotFound, "该 API 尚未在 Go 服务中提供")
				return
			}
			if strings.HasPrefix(r.URL.Path, prefix+"graph-webhooks/") && r.Method == "POST" {
				if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
					fail(w, 415, "不支持压缩正文")
					return
				}
				const limit = 1 << 20
				b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
				if err != nil {
					var large *http.MaxBytesError
					if errors.As(err, &large) {
						fail(w, 413, "请求正文过大")
					} else {
						fail(w, 400, "读取请求正文失败")
					}
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(b))
				r.ContentLength = int64(len(b))
			}
			// A migration proxy cannot enforce the Go resource grants.
			if c, err := r.Cookie("veyops_session"); db != nil && err == nil && len(c.Value) == 64 {
				actor, err := db.Session(r.Context(), c.Value)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					fail(w, 500, "无法核对访问范围")
					return
				}
				if err == nil && !globalSession(w, r, db, actor.ID) {
					return
				}
			}
			upstream.ServeHTTP(w, r)
			return
		}
		if (r.Method != "GET" && r.Method != "HEAD") || web == nil {
			http.NotFound(w, r)
			return
		}
		file := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if file == "" {
			file = "index.html"
		}
		if !fs.ValidPath(file) {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(web, file)
		if err != nil || !info.Mode().IsRegular() {
			if !errors.Is(err, os.ErrNotExist) || !strings.Contains(r.Header.Get("Accept"), "text/html") || path.Ext(file) != "" {
				http.NotFound(w, r)
				return
			}
			file = "index.html"
		}
		// Match the browser-facing Helmet policy of the existing static host.
		policy := "default-src 'self'; base-uri 'self'; font-src 'self' https: data:; form-action 'self'; frame-ancestors 'self'; img-src 'self' data:; object-src 'none'; script-src 'self'; script-src-attr 'none'; style-src 'self' https: 'unsafe-inline'"
		if os.Getenv("COOKIE_SECURE") == "true" {
			policy += "; upgrade-insecure-requests"
		}
		w.Header().Set("Content-Security-Policy", policy)
		http.ServeFileFS(w, r, web, file)
	}
	router.NotFound(fallback)
	router.MethodNotAllowed(fallback)
	return router
}
func invalid(route string, q url.Values) string {
	keys := map[string][]string{"search": {"q", "kind"}, "service-portal": {"q", "tag", "projectId", "favorites", "page", "pageSize"}, "service-portal/options": {"q", "kind", "page"}}
	allowed := keys[route]
	if allowed == nil {
		allowed = []string{"q", "tag", "projectId", "serviceId", "abnormal", "page", "pageSize"}
	}
	if route == "service-portal/options" && !q.Has("kind") {
		return "kind must be one of the following values: projects, tags"
	}
	for k, v := range q {
		if !slices.Contains(allowed, k) {
			return "property " + k + " should not exist"
		}
		if len(v) != 1 {
			return "invalid " + k
		}
		s := v[0]
		switch k {
		case "page", "pageSize":
			n, e := strconv.ParseInt(s, 10, 32)
			if e != nil || n < 1 || (k == "pageSize" && n > 50) {
				return "invalid " + k
			}
		case "q", "tag":
			limit := 160
			if k == "tag" {
				limit = 64
			}
			if len(utf16.Encode([]rune(s))) > limit || strings.ContainsRune(s, 0) {
				return "invalid " + k
			}
		case "projectId", "serviceId":
			if _, e := uuid.Parse(s); e != nil || len(s) != 36 {
				return "invalid " + k
			}
		case "abnormal", "favorites":
			if s != "true" && s != "false" {
				return "invalid " + k
			}
		case "kind":
			if route == "search" && !slices.Contains(catalog.Kinds, s) || route != "search" && s != "projects" && s != "tags" {
				return "invalid kind"
			}
		}
	}
	return ""
}

// The legacy catalog handlers use store.Session instead of control.authorize.
// Their aggregate reads are not resource-scoped. Never filter after pagination.
func globalSession(w http.ResponseWriter, r *http.Request, db *store.Store, id string) bool {
	var scoped bool
	if err := db.QueryRowContext(r.Context(), "select exists(select 1 from system_settings where key=$1)", "access:user:"+id).Scan(&scoped); err != nil {
		fail(w, 500, "无法核对访问范围")
		return false
	}
	if scoped {
		fail(w, 403, "请从授权工作台访问已分配的资源")
		return false
	}
	return true
}

func read(w http.ResponseWriter, r *http.Request, db *store.Store, route string, plan *modules.Plan) {
	w.Header().Set("Cache-Control", "private, no-store")
	c, err := r.Cookie("veyops_session")
	if err != nil || len(c.Value) != 64 {
		fail(w, 401, "请先登录")
		return
	}
	actor, err := db.Session(r.Context(), c.Value)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 401, "登录已过期，请重新登录")
		return
	}
	if err != nil {
		fail(w, 500, "服务器内部错误，请检查服务日志")
		return
	}
	if !globalSession(w, r, db, actor.ID) {
		return
	}
	if actor.MustChangePassword {
		fail(w, 403, "首次登录必须先修改密码")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, 400, "无效查询参数")
		return
	}
	if msg := invalid(route, q); msg != "" {
		fail(w, 400, msg)
		return
	}
	rd := catalog.Reader{Store: db}
	var data catalog.Row
	switch route {
	case "search":
		data, err = rd.SearchEnabled(r.Context(), q.Get("q"), q.Get("kind"), plan.Resource)
	case "service-portal":
		data, err = rd.Services(r.Context(), q, actor.ID)
	case "service-portal/options":
		data, err = rd.Options(r.Context(), q)
	default:
		data, err = rd.Projects(r.Context(), q)
	}
	if err != nil {
		slog.Error("catalog read failed", "route", route, "dialect", db.Dialect)
		fail(w, 500, "服务器内部错误，请检查服务日志")
		return
	}
	send(w, 200, map[string]any{"data": data})
}
