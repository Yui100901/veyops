package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func database(ctx context.Context, ro bool) (*store.Store, error) {
	driver := env("DATABASE_CLIENT", "sqlite")
	location := env("DATABASE_PATH", "data/database/app.db")
	if driver == "postgres" {
		location = os.Getenv("DATABASE_URL")
		if location == "" {
			return nil, errors.New("DATABASE_URL required for postgres")
		}
	}
	if driver == "sqlite" && !ro {
		if err := os.MkdirAll(filepath.Dir(location), 0700); err != nil {
			return nil, err
		}
	}
	return store.Open(ctx, driver, location, ro)
}
func Migrate(ctx context.Context) error {
	db, e := database(ctx, false)
	if e != nil {
		return e
	}
	defer db.Close()
	return db.Migrate(ctx)
}
func Serve(ctx context.Context) error {
	port := env("PORT", "3000")
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return errors.New("invalid PORT")
	}
	if zone := os.Getenv("TZ"); zone != "" {
		if _, e := time.LoadLocation(zone); e != nil {
			return errors.New("invalid TZ")
		}
	}
	address := net.JoinHostPort(env("HOST", "127.0.0.1"), port)
	target, e := url.Parse(env("TS_UPSTREAM", "http://127.0.0.1:3001"))
	if e != nil || target.Host == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" || (target.Path != "" && target.Path != "/") || (target.Scheme != "http" && target.Scheme != "https") {
		return errors.New("TS_UPSTREAM must be an HTTP(S) origin")
	}
	if target.Host == address || target.Port() == port && (target.Hostname() == "localhost" || target.Hostname() == "127.0.0.1" || target.Hostname() == "::1") {
		return errors.New("TS_UPSTREAM points to the Go listener")
	}
	enabled := map[string]bool{}
	for _, v := range strings.Split(os.Getenv("GO_READ_ROUTES"), ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := routes[v]; !ok {
			return fmt.Errorf("unknown GO_READ_ROUTES entry %q", v)
		}
		enabled[v] = true
	}
	var db *store.Store
	if len(enabled) > 0 {
		db, e = database(ctx, true)
		if e != nil {
			return e
		}
		defer db.Close()
	}
	modules, e := control.Modules(os.Getenv("GO_CONTROL_MODULES"))
	if e != nil {
		return e
	}
	var mount func(chi.Router)
	if len(modules) > 0 {
		writer, e := database(ctx, false)
		if e != nil {
			return e
		}
		defer writer.Close()
		api := control.New(writer, os.Getenv("COOKIE_SECURE") == "true")
		if modules["credentials"] || modules["git-catalog"] || modules["environment-sets"] {
			key, e := secrets.Key()
			if e != nil {
				return e
			}
			api.Vault, e = secrets.New(key)
			if e != nil {
				return e
			}
		}
		if modules["auth"] {
			password, e := api.Initialize(ctx, os.Getenv("ADMIN_PASSWORD"))
			if e != nil {
				return e
			}
			if password != "" {
				fmt.Fprintf(os.Stderr, "veyops generated initial password for root: %s\n", password)
			}
		}
		mount = func(r chi.Router) { api.Register(r, modules, Version) }
	}
	var web fs.FS
	root, e := os.OpenRoot(env("WEB_DIST", "apps/web/dist"))
	if e == nil {
		defer root.Close()
		web = root.FS()
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	listener, e := net.Listen("tcp", address)
	if e != nil {
		return e
	}
	server := &http.Server{Handler: newRouter(db, target, enabled, web, mount), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := server.Shutdown(shutdown); e != nil {
		_ = server.Close()
	}
	e = <-done
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
