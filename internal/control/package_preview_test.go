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
	"mime/multipart"
	"os"
	"path/filepath"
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
	report, err := previewMedia(t.Context(), archive, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := report["containers"].([]object)[0]
	if c["name"] != "orders" || c["volumes"].([]string)[0] != "orders-data" || len(report["volumePayloads"].([]string)) != 0 {
		t.Fatal(report)
	}
	if err = os.Remove(archive[:len(archive)-3] + "002"); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), archive, nil); !errors.Is(err, bundle.ErrPart) {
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
	if _, err = previewMedia(t.Context(), dir, nil); !errors.Is(err, bundle.ErrChecksum) {
		t.Fatalf("changed content: %v", err)
	}
	if err = os.WriteFile(filepath.Join(dir, "checksums.txt.sig"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = previewMedia(t.Context(), dir, nil); !errors.Is(err, bundle.ErrSignature) {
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
	if _, _, err = stageMedia(multipart.NewReader(&buf, w.Boundary()), t.TempDir()); err == nil {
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
	if _, err = previewMedia(t.Context(), f.Name(), nil); err == nil {
		t.Fatal("accepted path outside extraction root")
	}
}
