package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/google/uuid"
)

func TestGraphDependencyCache(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires a Linux loopback target")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm required for isolated package test")
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		var pkg bytes.Buffer
		gz := gzip.NewWriter(&pkg)
		tw := tar.NewWriter(gz)
		for _, f := range [][2]string{{"package.json", `{"name":"pilot-local","version":"1.0.0","main":"index.js"}`}, {"index.js", "module.exports = 42"}} {
			if err := tw.WriteHeader(&tar.Header{Name: "package/" + f[0], Mode: 0644, Size: int64(len(f[1]))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(f[1])); err != nil {
				t.Fatal(err)
			}
		}
		if tw.Close() != nil || gz.Close() != nil {
			t.Fatal("test package")
		}
		hash := sha512.Sum512(pkg.Bytes())
		var downloads atomic.Int32
		repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/package.tgz" {
				http.NotFound(w, r)
				return
			}
			downloads.Add(1)
			// Fixed latency makes the cold/warm comparison reproducible. No public registry.
			timer := time.NewTimer(1100 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-r.Context().Done():
				return
			case <-timer.C:
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(pkg.Bytes())
		}))
		t.Cleanup(repo.Close)
		manifest := `{"name":"sample","version":"1.0.0","dependencies":{"pilot-local":"1.0.0"}}`
		lock := `{"name":"sample","version":"1.0.0","lockfileVersion":3,"packages":{"":` + manifest + `,"node_modules/pilot-local":{"version":"1.0.0","resolved":"` + repo.URL + `/package.tgz","integrity":"sha512-` + base64.StdEncoding.EncodeToString(hash[:]) + `"}}}`
		nodes := items(p.flow["nodes"])
		write := object{"command": "echo '" + manifest + "' >package.json; echo '" + lock + "' >package-lock.json"}
		cache := object{"tool": "NPM", "lockFile": "package-lock.json", "toolchain": "node22-npm11", "maxMiB": 1, "expireDays": 7}
		cfg := object{"dependencyCache": cache, "installCommand": `set -eu
if test -n "${VEYOPS_DEPENDENCY_CACHE:-}"; then
  echo 'private-marker' >"$VEYOPS_DEPENDENCY_CACHE/.npmrc"
  test ! -e "$VEYOPS_DEPENDENCY_CACHE/credential"
  echo 'private-marker' >"$VEYOPS_DEPENDENCY_CACHE/credential"
else
  export npm_config_cache="$PWD/uncached"
fi
npm ci --no-audit --fund=false --fetch-retries=0 --ignore-scripts --prefer-offline --registry=` + repo.URL, "buildCommand": `test -z "${VEYOPS_DEPENDENCY_CACHE:-}" && test "$(node -p 'require("pilot-local")')" = 42`}
		p.flow["nodes"] = []any{nodes[0], object{"id": "log", "type": "SHELL", "name": "prepare", "shell": write}, object{"id": "compile", "name": "compile", "type": "BUILD", "build": cfg}, nodes[2]}
		p.flow["edges"] = []any{object{"from": "start", "to": "log"}, object{"from": "log", "to": "compile"}, object{"from": "compile", "to": "end"}}
		p.publish(t)
		preview := func(inputs object) object {
			t.Helper()
			return p.post(t, "flows/start/preview", object{"version": 1, "inputs": inputs}, 201)
		}
		p.post(t, "flows/start/preview", object{"version": 1, "inputs": object{"dependencyCache": "arbitrary"}}, 400)
		run := func(mode, status string, want int32) {
			t.Helper()
			p.publish(t)
			args := object{}
			if mode != "" {
				args["dependencyCache"] = mode
			}
			plan := preview(args)
			previews := items(at(plan, "simplified", "dependencyCaches"))
			if len(previews) != 1 || at(previews[0], "maxMiB") != float64(1) {
				t.Fatal(previews)
			}
			req := object{"version": 1, "inputs": args, "expectedConfigurationHash": plan["configurationHash"], "idempotencyKey": uuid.NewString()}
			started := p.post(t, "flows/start/run", req, 201)
			out := p.wait(t, started, "SUCCESS")
			caches := items(out["dependencyCaches"])
			if len(caches) != 1 || at(caches[0], "cache", "status") != status || downloads.Load() != want {
				t.Fatal(status, caches, downloads.Load(), want)
			}
			t.Logf("%s install %.0f ms, downloads %d, saved %.0f bytes", status, at(caches[0], "durationMs"), downloads.Load(), at(caches[0], "cache", "savedBytes"))
		}
		run("", "MISS", 1)
		run("", "HIT", 1)
		if used := at(items(at(preview(object{}), "simplified", "dependencyCaches"))[0], "usedBytes"); used == nil || used == float64(0) {
			t.Fatal(used)
		}
		root := filepath.Join(p.logs, depcache.Directory)
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 1 {
			t.Fatal(err, entries)
		}
		cachePath := filepath.Join(root, entries[0].Name())
		if data, err := os.ReadFile(cachePath); err != nil || bytes.Contains(data, []byte("private-marker")) {
			t.Fatal("credential leaked")
		}
		if err := os.WriteFile(cachePath, []byte("corrupted"), 0600); err != nil {
			t.Fatal(err)
		}
		run("", "CORRUPT", 2)
		run("SKIP", "SKIP", 3)
		run("REBUILD", "REBUILD", 4)
		write["command"] = field(write, "command") + "; echo >>package-lock.json"
		run("", "MISS", 5)
		run("", "HIT", 5)
		cache["lockFile"] = "../package-lock.json"
		p.publish(t)
		p.post(t, "flows/start/preview", object{"version": 1}, 400)
	})
}
