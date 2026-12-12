package imagearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sample(t *testing.T, missing bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	a := tar.NewWriter(&buf)
	put := func(k string, b []byte) {
		t.Helper()
		if e := a.WriteHeader(&tar.Header{Name: k, Mode: 0600, Size: int64(len(b))}); e != nil {
			t.Fatal(e)
		}
		if _, e := a.Write(b); e != nil {
			t.Fatal(e)
		}
	}
	cfg := []byte(`{"architecture":"amd64","os":"linux"}`)
	key := fmt.Sprintf("%x.json", sha256.Sum256(cfg))
	put(key, cfg)
	if !missing {
		put("layer.tar", bytes.Repeat([]byte{123}, 8192))
	}
	m, _ := json.Marshal([]any{map[string]any{"Config": key, "Layers": []string{"layer.tar"}}})
	put("manifest.json", m)
	if e := a.Close(); e != nil {
		t.Fatal(e)
	}
	return buf.Bytes()
}
func TestArchiveShape(t *testing.T) {
	b := sample(t, false)
	var out bytes.Buffer
	if _, e := inspectStream(bytes.NewReader(b), &out); e != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatal(e)
	}
	for _, bad := range [][]byte{b[:6500], b[:len(b)-512], b[:len(b)-1024], append(append([]byte{}, b...), 'x'), sample(t, true)} {
		if _, e := inspectStream(bytes.NewReader(bad), io.Discard); e == nil {
			t.Fatal("accepted incomplete archive")
		}
	}
	id := uuid.NewString()
	dir := t.TempDir()
	if e := os.Symlink(t.TempDir(), filepath.Join(dir, "logs")); e != nil {
		t.Skip(e)
	}
	if _, e := taskFolder(dir, id, "logs/2026/11/"+id+".log"); e == nil {
		t.Fatal("accepted symlink")
	}
}
func TestLiveDownload(t *testing.T) {
	socket := os.Getenv("VEYOPS_DOWNLOAD_SOCKET")
	if socket == "" {
		t.Skip("requires real Docker Engine")
	}
	c, e := dockerendpoint.Open(socket, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	ctx := t.Context()
	info, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		t.Fatal(e)
	}
	const ref = "busybox:1.36.1"
	im, e := c.ImageInspect(ctx, ref)
	if e != nil {
		t.Fatal(e)
	}
	id := uuid.NewString()
	key := "logs/2026/12/" + id + ".log"
	dir := t.TempDir()
	run := func(image string, guard func(context.Context) error) (Evidence, error) {
		return ExportDownload(ctx, c, dir, id, key, info.Info.ID, ref, image, guard)
	}
	allow := func(context.Context) error { return nil }
	file := filepath.Join(dir, key+".image.tar.gz")
	if _, e = run("sha256:"+strings.Repeat("0", 64), allow); e == nil {
		t.Fatal("stale image accepted")
	}
	if _, e = run(im.ID, func(context.Context) error { return context.Canceled }); e == nil {
		t.Fatal("cancelled publication")
	}
	if _, e = os.Stat(file); !os.IsNotExist(e) {
		t.Fatal("partial archive published", e)
	}
	r, e := run(im.ID, allow)
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(b)
	if r.Bytes != int64(len(b)) || r.Checksum != hex.EncodeToString(sum[:]) || r.ImageID != im.ID || r.EngineID != info.Info.ID {
		t.Fatal(r)
	}
	preview, err := Receive(ctx, dir, uuid.NewString(), bytes.NewReader(b), 128<<20)
	if err != nil || len(preview.Images) != 1 || preview.Images[0].ImageID != r.Config || preview.Checksum != r.Checksum {
		// Log only the layout of this public CI fixture. No config, commands or environment.
		if stream, openErr := gzip.NewReader(bytes.NewReader(b)); openErr == nil {
			archive := tar.NewReader(stream)
			for {
				h, readErr := archive.Next()
				if readErr != nil {
					break
				}
				if h.Name == "index.json" || h.Name == "manifest.json" {
					if meta, readErr := io.ReadAll(io.LimitReader(archive, 8192)); readErr == nil {
						t.Logf("%s = %s", h.Name, meta)
					}
				}
			}
			stream.Close()
		}
		t.Fatal("cannot import platform export", preview, err)
	}
	gz, e := gzip.NewReader(bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	digest, e := inspectStream(gz, io.Discard)
	if e != nil || digest != r.Config {
		t.Fatal(digest, e)
	}
	if _, e = run(im.ID, allow); e == nil {
		t.Fatal("overwrote existing download")
	}
}
