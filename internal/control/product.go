package control

import (
	"net/http"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

// Register keeps the gateway flags intact for frozen migration comparisons.
// A product host instead mounts a subset of the complete resolved router so
// e.g. monitoring can own its catalogue without the log collector running.
func (a *API) Register(r chi.Router, m map[string]bool, version string) {
	if a.Plan == nil {
		a.registerLegacy(r, m, version)
		return
	}
	all, _ := Modules("*")
	source := chi.NewRouter()
	a.registerLegacy(source, all, version)
	installed := a.Plan.Potential()
	err := chi.Walk(source, func(method, path string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		if installed.Route(method, path) {
			r.MethodFunc(method, path, func(w http.ResponseWriter, req *http.Request) {
				if method == "GET" && (path == prefix+"modules" || path == prefix+"modules/manage") {
					defer a.Plan.Admit()()
				}
				if !a.Plan.Route(method, path) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":{"code":"HTTP_404","message":"模块未启用"}}`))
					return
				}
				h.ServeHTTP(w, req)
			})
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
}
func (q *request) moduleCapabilities() (any, error) {
	p := q.api.Plan
	if p == nil {
		p, _ = modules.Resolve("")
	}
	provided := map[string][]string{}
	for _, d := range modules.Definitions() {
		if p.Has(d.ID) {
			provided[d.ID] = d.Provides
		}
	}
	tools := []string{}
	if p.Has("ai") {
		tools = p.Bindings("tool")
	}
	return object{
		"tools":    tools,
		"revision": p.Revision(), "availability": q.ModuleHealth(), "installed": p.InstalledNames(), "enabled": p.Names(), "missingOptional": p.Degraded(), "capabilities": provided,
		"navigation": p.Bindings("ui"), "resourceKinds": p.Bindings("resource"), "timers": p.Bindings("timer"),
		"subscriptions": p.Bindings("subscription"), "taskTypes": p.Bindings("task"),
	}, nil
}
func (a *API) agentTools(turn *chatTurn) ([]object, map[string]bool) {
	defs, allowed := turn.tools()
	out := defs[:0]
	for _, d := range defs {
		name := field(obj(d["function"]), "name")
		if a.Plan.AllowsTool(name) {
			out = append(out, d)
		} else {
			delete(allowed, name)
		}
	}
	return out, allowed
}
