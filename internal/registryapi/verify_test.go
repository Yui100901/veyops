package registryapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestVerify(t *testing.T) {
	for _, mode := range []string{"anonymous", "basic", "bearer", "foreign", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization := r.Header.Get("Authorization")
				w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
				if r.URL.Path == "/token" {
					if mode != "bearer" || authorization != "Basic dTpw" {
						t.Error("unexpected token exchange")
						w.WriteHeader(403)
						return
					}
					fmt.Fprint(w, `{"token":"test.registry.token"}`)
					return
				}
				if mode == "anonymous" {
					if authorization != "" {
						t.Error("credential sent on anonymous ping")
					}
					return
				}
				if mode == "redirect" {
					w.Header().Set("Location", "https://invalid.test/token")
					w.WriteHeader(302)
					return
				}
				if mode == "basic" && authorization == "Basic dTpw" || mode == "bearer" && authorization == "Bearer test.registry.token" {
					return
				}
				realm := "https://" + r.Host + "/token"
				if mode == "foreign" {
					realm = "https://invalid.test/token"
				}
				if mode == "basic" {
					w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
				} else {
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+realm+`", service="images"`)
				}
				w.WriteHeader(401)
			}))
			defer s.Close()
			u, _ := url.Parse(s.URL)
			reach, auth := Verify(t.Context(), u.Host, "u", "p", s.Client().Transport)
			wantAuth := mode == "basic" || mode == "bearer"
			if reach != (wantAuth || mode == "anonymous") || auth != wantAuth {
				t.Fatal(mode, reach, auth)
			}
		})
	}
}
