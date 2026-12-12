package bootstrap

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/Yui100901/veyops/internal/control"
	"github.com/go-chi/chi/v5"
)

// WriteRoutes lists the public handlers that can be mounted in this build.
// Registration can include an upstream call inside the handler.
func WriteRoutes(w io.Writer) error {
	bindings := map[string][]string{}
	collect := func(router chi.Routes, flag string) error {
		return chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			key := method + " " + route
			bindings[key] = append(bindings[key], flag)
			return nil
		})
	}
	for _, module := range control.ModuleNames() {
		r := chi.NewRouter()
		control.New(nil, false).Register(r, map[string]bool{module: true}, Version)
		if err := collect(r, "GO_CONTROL_MODULES="+module); err != nil {
			return err
		}
	}
	// The same router installs the public health handler and catalog reads.
	for toggle := range routes {
		r := newRouter(nil, &url.URL{}, map[string]bool{toggle: true}, nil, nil).(*chi.Mux)
		err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			key := method + " " + route
			if route == prefix+"health" {
				bindings[key] = []string{"always"}
			} else {
				bindings[key] = []string{"GO_READ_ROUTES=" + toggle}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, flags := range bindings {
		slices.Sort(flags)
	}
	return json.NewEncoder(w).Encode(bindings)
}
