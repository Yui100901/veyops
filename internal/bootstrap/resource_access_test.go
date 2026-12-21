package bootstrap

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
)

func TestCatalogRequiresGlobalAccess(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "data.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	put := func(q string, a ...any) {
		t.Helper()
		if _, err := db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("d", 64)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('member','member','test','OPERATOR',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('session','member',?,?,0)", fmt.Sprintf("%x", sha256.Sum256([]byte(token))), time.Now().Add(time.Hour).UnixMilli())
	put("insert into system_settings(key,value_json,updated_at) values('access:user:member','{}',0)")
	enabled := map[string]bool{}
	for route := range routes {
		enabled[route] = true
	}
	router := New(db, nil, enabled, nil)
	for route := range routes {
		req := httptest.NewRequest(http.MethodGet, prefix+route, nil)
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%s: got %d, expected 403", route, rec.Code)
		}
	}
}
