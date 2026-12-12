package registryapi

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// The smoke workflow first publishes fleet/source:v1 into its disposable, authenticated TLS registry.
func TestLivePrivateRegistryArchive(t *testing.T) {
	addr := os.Getenv("TEST_FLEET_TLS_REGISTRY")
	if addr == "" {
		t.Skip("requires isolated private registry")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	tr, e := ExtraCA(os.Getenv("NODE_EXTRA_CA_CERTS"))
	if e != nil {
		t.Fatal(e)
	}
	repo := "fleet/source"
	c, e := Distribution(addr, "runner", os.Getenv("TEST_DOCKER_REGISTRY_PASSWORD"), repo, tr)
	if e != nil {
		t.Fatal(e)
	}
	p, e := c.Tags(ctx, repo, 1, "")
	if e != nil || len(p.Names) == 0 {
		t.Fatal(p, e)
	}
	denied, _ := Distribution(addr, "runner", "invalid", repo, tr)
	if _, e = Page(ctx, denied, repo, ""); e == nil {
		t.Fatal("revoked credential read a private page")
	}
	platform := oci.Platform{OS: "linux", Architecture: "amd64"}
	tag := "veyops-smoke/" + uuid.NewString() + ":import"
	opts := images.ExportOptions{Platform: platform, TempDir: t.TempDir(), MaxDownload: 64 << 20, MaxExpanded: 128 << 20}
	file, e := os.CreateTemp(t.TempDir(), "export-*.tar")
	if e != nil {
		t.Fatal(e)
	}
	defer file.Close()
	exported, e := c.Export(ctx, repo, "v1", tag, file, opts)
	if e != nil {
		t.Fatal(e)
	}
	digest, e := Digest(ctx, c, repo, "v1")
	if e != nil || exported.ReferenceDigest.String() != digest {
		t.Fatal("reference digest changed", digest, e)
	}
	socket := os.Getenv("VEYOPS_REGISTRY_LOAD_SOCKET")
	if socket == "" {
		return
	}
	cli, e := engine.New(engine.Options{Host: "unix://" + socket})
	if e != nil {
		t.Fatal(e)
	}
	defer cli.Close()
	dest := images.Engine{Client: cli}
	if _, e = file.Seek(0, io.SeekStart); e != nil {
		t.Fatal(e)
	}
	defer func() { _, _ = cli.ImageRemove(context.WithoutCancel(ctx), tag, client.ImageRemoveOptions{}) }()
	if _, e = dest.Load(ctx, file, io.Discard); e != nil {
		t.Fatal(e)
	}
	if _, e = dest.VerifyLoaded(ctx, tag, exported.ImageID, opts); e != nil {
		t.Fatal(e)
	}
}
