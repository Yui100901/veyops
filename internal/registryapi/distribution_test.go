package registryapi

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestScopedDistribution(t *testing.T) {
	for _, mode := range []string{"basic", "bearer", "foreign", "missing", "null", "digest"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					if r.URL.Query().Get("scope") != "repository:org/app:pull" || r.Header.Get("Authorization") != "Basic dTpw" {
						t.Error("token scope or credential mismatch")
					}
					fmt.Fprint(w, `{"access_token":"granted"}`)
					return
				}
				if mode == "digest" {
					fmt.Fprint(w, "index")
					return
				}
				auth := r.Header.Get("Authorization")
				if auth == "" {
					header := `Basic realm="reg"`
					if mode != "basic" {
						realm := "https://" + r.Host + "/token"
						if mode == "foreign" {
							realm = "https://example.invalid/token"
						}
						header = `Bearer realm="` + realm + `",scope="repository:other:push"`
					}
					w.Header().Set("WWW-Authenticate", header)
					w.WriteHeader(401)
					return
				}
				if (mode == "basic" && auth != "Basic dTpw") || (mode != "basic" && auth != "Bearer granted") {
					t.Error("wrong authorization")
					w.WriteHeader(403)
					return
				}
				if r.URL.Query().Get("n") != "100" {
					t.Error("wrong page size")
				}
				switch mode {
				case "missing":
					fmt.Fprint(w, `{}`)
				case "null":
					fmt.Fprint(w, `{"tags":null}`)
				default:
					w.Header().Set("Link", `</v2/org/app/tags/list?last=v1>; rel="next"`)
					fmt.Fprint(w, `{"tags":["v1"]}`)
				}
			}))
			defer s.Close()
			u, _ := url.Parse(s.URL)
			c, e := Distribution(u.Host, "u", "p", "org/app", s.Client().Transport)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "digest" {
				d, e := Digest(t.Context(), c, "org/app", "v1")
				if e != nil || d != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("index"))) {
					t.Fatal(d, e)
				}
				return
			}
			p, e := Page(t.Context(), c, "org/app", "")
			if mode == "foreign" || mode == "missing" {
				if e == nil {
					t.Fatal("accepted invalid challenge or page")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if mode != "null" && (p.Next != "v1" || len(p.Names) != 1) {
				t.Fatal(p)
			}
		})
	}
}
func TestRegistryAddress(t *testing.T) {
	for _, s := range []string{"https://secret@example.test", "host:0", "host:65536", "a..b", "-example", "127.1", "0x7f000001"} {
		if _, e := Address(s); e == nil {
			t.Errorf("accepted %s", s)
		}
	}
	s, e := Address("REG.EXAMPLE:05000")
	if e != nil || s != "reg.example:5000" {
		t.Fatal(s, e)
	}
}
