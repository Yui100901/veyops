package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

func TestOfflinePackagePreflight(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"manifest.json": `{"version":1,"container_name":"orders","inspect_file":"inspect.json","volumes":[{"name":"orders-data","file":"vol.json"}]}`, "inspect.json": `{"Name":"/orders","Config":{"Image":"orders:1"}}`, "vol.json": `{"Name":"orders-data"}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("VEYOPS_APP_TRUSTED_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	archive, err := bundle.Pack(t.Context(), dir, filepath.Join(t.TempDir(), "orders.tgz"), bundle.PackOptions{SigningKey: priv, SplitSize: 128})
	if err != nil {
		t.Fatal(err)
	}
	report, err := previewMedia(t.Context(), archive, nil, packageLimit)
	if err != nil {
		t.Fatal(err)
	}
	c := report["containers"].([]object)[0]
	if c["name"] != "orders" || c["embeddedImage"] != false || c["volumes"].([]string)[0] != "orders-data" || len(report["volumePayloads"].([]string)) != 0 {
		t.Fatal(report)
	}
	if err = os.Remove(archive[:len(archive)-3] + "002"); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), archive, nil, packageLimit); !errors.Is(err, bundle.ErrPart) {
		t.Fatalf("missing part: %v", err)
	}
	if err = bundle.WriteChecksums(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err = bundle.Sign(t.Context(), dir, priv); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "vol.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), dir, nil, packageLimit); !errors.Is(err, bundle.ErrChecksum) {
		t.Fatalf("changed content: %v", err)
	}
	if err = os.WriteFile(filepath.Join(dir, "checksums.txt.sig"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), dir, nil, packageLimit); !errors.Is(err, bundle.ErrSignature) {
		t.Fatalf("changed signature: %v", err)
	}
}
func TestRejectMediaPathEscape(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	p, err := w.CreateFormFile("media", "../other.tgz")
	if err != nil {
		t.Fatal(err)
	}
	p.Write([]byte("untrusted"))
	w.Close()
	if _, err = stageMedia(multipart.NewReader(&buf, w.Boundary()), t.TempDir(), packageLimit); err == nil {
		t.Fatal("escaped staging boundary")
	}
}

func TestRejectTraversalInsideMedia(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "invalid.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err = tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0600, Size: 0}); err != nil {
		t.Fatal(err)
	}
	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), f.Name(), nil, packageLimit); err == nil {
		t.Fatal("accepted path outside extraction root")
	}
}

func TestSplitMediaSpaceBudget(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, name := range []string{"app.tgz.enc.part-001", "app.tgz.enc.part-002", "app.tgz.enc.parts.json"} {
		p, err := w.CreateFormFile("media", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(p, "1234"); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	read := func() *multipart.Reader { return multipart.NewReader(bytes.NewReader(buf.Bytes()), w.Boundary()) }
	dir := t.TempDir()
	if _, err := stageMedia(read(), dir, 7); !errors.Is(err, errMediaSpace) {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "app.tgz.enc.part-002"))
	if err != nil || info.Size() != 3 {
		t.Fatalf("second part exceeded the remaining upload budget: %v, %v", info, err)
	}
	m, err := stageMedia(read(), t.TempDir(), 12)
	if err != nil {
		t.Fatal(err)
	}
	// Twelve upload bytes, eight for reassembly, eight for decryption.
	if _, err = m.expandedLimit(28); !errors.Is(err, errMediaSpace) {
		t.Fatal(err)
	}
	if limit, err := m.expandedLimit(35); err != nil || limit != 7 {
		t.Fatal(limit, err)
	}
}

func TestMediaPreviewOnLimitedFilesystem(t *testing.T) {
	fs := os.Getenv("VEYOPS_TEST_MEDIA_FILESYSTEM")
	if fs == "" {
		t.Skip("requires a dedicated 96 MiB temporary filesystem")
	}
	dir, err := os.MkdirTemp(fs, "preview-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	source := t.TempDir()
	for name, data := range map[string]string{"manifest.json": `{"version":1,"container_name":"test","inspect_file":"inspect.json"}`, "inspect.json": `{"Name":"/test","Config":{"Image":"test:1"}}`} {
		if err = os.WriteFile(filepath.Join(source, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archives := t.TempDir()
	pack := func(name string) string {
		file, err := bundle.Pack(t.Context(), source, filepath.Join(archives, name), bundle.PackOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	small := pack("small.tgz")
	// Zeroes compress well but consume the entire declared size on extraction.
	if err = os.WriteFile(filepath.Join(source, "payload"), make([]byte, 20<<20), 0600); err != nil {
		t.Fatal(err)
	}
	large := pack("large.tgz")
	t.Setenv("TMPDIR", dir)
	t.Setenv("VEYOPS_APP_TRUSTED_KEY", "")
	t.Setenv("VEYOPS_APP_REQUIRE_SIGNATURE", "")
	api := New(nil, false)
	run := func(reader io.Reader, want int) {
		t.Helper()
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		part, err := w.CreateFormFile("media", "test.tgz")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.Copy(part, reader); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		q := request{api: api, Request: req}
		_, err = q.previewPackage()
		if want == 200 && err != nil {
			t.Fatal(err)
		}
		if want != 200 {
			var p *problem
			if !errors.As(err, &p) || p.status != want {
				t.Fatalf("expected %d, got %v", want, err)
			}
		}
		entries, e := os.ReadDir(dir)
		if e != nil || len(entries) != 0 {
			t.Fatalf("staging or extraction leaked: %v, %v", entries, e)
		}
	}
	available, err := tempFreeBytes(t.Context(), dir)
	if err != nil || available < mediaFreeReserve+8<<20 || available > 96<<20 {
		t.Fatalf("invalid test filesystem: %d bytes, %v", available, err)
	}
	for _, item := range []struct {
		filename string
		status   int
	}{{small, 200}, {large, 422}} {
		f, err := os.Open(item.filename)
		if err != nil {
			t.Fatal(err)
		}
		run(f, item.status)
		f.Close()
	}
	run(strings.NewReader(strings.Repeat("x", 17<<20)), 507)
}
