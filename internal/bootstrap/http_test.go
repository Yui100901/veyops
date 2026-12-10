package bootstrap

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestGatewayTransports(t *testing.T) {
	seen := make(chan []byte, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case prefix + "graph-webhooks/x":
			if r.Header.Get("X-User-Id") != "" {
				t.Error("identity header forwarded")
			}
			body, _ := io.ReadAll(r.Body)
			seen <- body
			w.WriteHeader(202)
		case prefix + "logs":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, "data: first")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case prefix + "download":
			w.Header().Set("Content-Disposition", "attachment; filename=example.bin")
			w.Write([]byte{0, 255, 1})
		default:
			fail(w, 404, "missing")
		}
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	web := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("root")}}
	host := httptest.NewServer(New(nil, u, nil, web))
	defer host.Close()
	client := host.Client()
	client.Timeout = 2 * time.Second
	for _, size := range []int{0, 1 << 20, (1 << 20) + 1} {
		body := bytes.Repeat([]byte(" "), size)
		if size == 0 {
			body = []byte("{  \"utf8\": \"原文\" }\n")
		}
		req, _ := http.NewRequest("POST", host.URL+prefix+"graph-webhooks/x", bytes.NewReader(body))
		req.Header.Set("X-User-Id", "forged")
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		resp.Body.Close()
		if size > 1<<20 {
			if resp.StatusCode != 413 {
				t.Fatal(resp.Status)
			}
			select {
			case <-seen:
				t.Fatal("partial webhook forwarded")
			default:
			}
			continue
		}
		if resp.StatusCode != 202 || !bytes.Equal(<-seen, body) {
			t.Fatal("webhook changed")
		}
	}
	resp, e := client.Get(host.URL + prefix + "logs")
	if e != nil {
		t.Fatal(e)
	}
	line, e := bufio.NewReader(resp.Body).ReadString('\n')
	resp.Body.Close()
	if e != nil || line != "data: first\n" {
		t.Fatal(line, e)
	}
	for _, tc := range []struct {
		path     string
		status   int
		contains string
	}{{"/projects/graph", 200, "root"}, {"/assets/missing.js", 404, ""}, {prefix + "missing", 404, "HTTP_404"}, {prefix + "health", 200, "version"}, {prefix + "download", 200, string([]byte{0, 255, 1})}} {
		req, _ := http.NewRequest("GET", host.URL+tc.path, nil)
		req.Header.Set("Accept", "text/html")
		r, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != tc.status || !strings.Contains(string(b), tc.contains) {
			t.Fatalf("%s: %s %q", tc.path, r.Status, b)
		}
	}
}
