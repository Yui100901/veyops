package control

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func TestLiveEngineImageOperations(t *testing.T) {
	host := os.Getenv("VEYOPS_GO_IMAGE_REGISTRY")
	if host == "" {
		t.Skip("requires private registry and two isolated engines")
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
	defer stop()
	dir := t.TempDir()
	db, err := store.Open(ctx, "sqlite", filepath.Join(dir, "test.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a := New(db, false)
	a.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Initialize(ctx, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	q := a.recoveryRequest(ctx)
	cred := uuid.NewString()
	reg := uuid.NewString()
	server := uuid.NewString()
	envelope, err := a.Vault.Seal(map[string]string{"username": "runner", "password": os.Getenv("TEST_DOCKER_REGISTRY_PASSWORD")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,metadata_json,status,created_by,created_at,updated_at) select ?,'fixture','DOCKER_REGISTRY',?,?,?,'v1','{}','ACTIVE',id,0,0 from users where username='root'", cred, envelope.Ciphertext, envelope.Nonce, envelope.Tag); err != nil {
		t.Fatal(err)
	}
	if _, err = q.exec("insert into registries(id,name,registry_url,credential_id,created_at) values(?,'fixture',?,?,0)", reg, host, cred); err != nil {
		t.Fatal(err)
	}
	socket := os.Getenv("TEST_DOCKER_SOCKET")
	open := func(path string) *client.Client {
		c, err := engine.New(engine.Options{Host: "unix://" + path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	src := open(socket)
	dst := open(os.Getenv("VEYOPS_REGISTRY_LOAD_SOCKET"))
	ref := host + "/veyops/changes:" + uuid.NewString()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if err = tw.WriteHeader(&tar.Header{Name: "marker", Mode: 0600, Size: 0}); err != nil {
		t.Fatal(err)
	}
	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}
	importCmd := exec.CommandContext(ctx, "docker", "--host", "unix://"+socket, "import", "-", ref)
	importCmd.Stdin = &archive
	if out, err := importCmd.CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %s: %v", out, err)
	}
	srcImage, err := src.ImageInspect(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = src.ImageRemove(context.Background(), ref, client.ImageRemoveOptions{}) }()
	info, err := src.Info(ctx, client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := q.checkBinding(cred, "registry", reg)
	if err != nil {
		t.Fatal(err)
	}
	m := imageAction{Operation: "PUSH", Reference: ref, ImageID: srcImage.ID, EngineIDs: map[string]string{server: info.Info.ID}, Registry: &registrySnapshot{reg, host, &cred, binding.stamp}}
	evidence := map[string]string{}
	if err = q.changeImage(ctx, src, m, server, evidence, context.Context.Err); err != nil || evidence["digest"] == "" {
		t.Fatal("push", err, evidence)
	}
	digest := evidence["digest"]

	// Exercise the native fleet path against the TLS registry populated by
	// docker-engine-smoke. Its address and credentials must stay out of receipts.
	if tls := os.Getenv("TEST_FLEET_TLS_REGISTRY"); tls != "" {
		a.RegistryTransport, err = registryapi.ExtraCA(os.Getenv("NODE_EXTRA_CA_CERTS"))
		if err != nil {
			t.Fatal(err)
		}
		cred := fleetRegistry{address: tls, user: "runner", password: os.Getenv("TEST_DOCKER_REGISTRY_PASSWORD")}
		pair := fleetRegistries{source: cred, target: cred}
		opts := fleetPreview{Platform: "linux/amd64", Prefix: "verify-" + uuid.NewString(), TargetRegistry: "target"}
		check, _, err := opts.previewSync(q, src, info.Info.ID, server, "fleet/source:v1", pair)
		if err != nil {
			t.Fatal("fleet sync preview", err)
		}
		defer src.ImageRemove(context.Background(), check.local(), client.ImageRemoveOptions{})
		guard := func(ctx context.Context) error { return ctx.Err() }
		got, err := check.apply(q, src, pair, server, guard)
		if err != nil || got == "" {
			t.Fatal("fleet sync", err, got)
		}
		if _, err = q.fleetInventory(ctx, src, info.Info.ID, sshTarget{ID: server}); err != nil {
			t.Fatal("fleet inventory", err)
		}
		set, err := imagearchive.PlanSet(ctx, src, info.Info.ID, []string{ref, check.local()})
		if err != nil {
			t.Fatal(err)
		}
		task := uuid.NewString()
		if _, err = set.Export(ctx, src, dir, task, "logs/2026/01/"+task+".log", guard); err != nil {
			t.Fatal("fleet multi-image export", err)
		}
	}

	if _, err = src.ImageRemove(ctx, ref, client.ImageRemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	m.Operation = "PULL"
	if err = q.changeImage(ctx, src, m, server, evidence, context.Context.Err); err != nil || evidence["digest"] != digest || evidence["imageId"] != srcImage.ID {
		t.Fatal("pull", err, evidence)
	}
	m.Operation = "TAG"
	m.NewReference = os.Getenv("TEST_DOCKER_IMAGE")
	if err = q.changeImage(ctx, src, m, server, evidence, context.Context.Err); err == nil {
		t.Fatal("overwrote existing tag")
	}
	images, err := src.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range images.Items {
		if im.ID == m.ImageID {
			tags := append([]string{}, im.RepoTags...)
			ds := append([]string{}, im.RepoDigests...)
			slices.Sort(tags)
			slices.Sort(ds)
			m.DeletionIdentity = selectionHash([]any{info.Info.ID, im.ID, tags, ds, im.Created})
		}
	}
	if m.DeletionIdentity == "" {
		t.Fatal("missing preview")
	}
	// A container is created after the preview. A delete may proceed only after it is removed.
	out, err := exec.CommandContext(ctx, "docker", "--host", "unix://"+socket, "create", ref, "true").Output()
	if err != nil {
		t.Fatal(err)
	}
	foreign := string(bytes.TrimSpace(out))
	defer src.ContainerRemove(context.Background(), foreign, client.ContainerRemoveOptions{Force: true})
	if err = q.deleteReviewedImage(ctx, src, m, server, evidence, func(*request) error { return ctx.Err() }); err == nil {
		t.Fatal("new container reference ignored")
	}
	if _, err = src.ContainerRemove(ctx, foreign, client.ContainerRemoveOptions{}); err != nil {
		t.Fatal(err)
	}

	// Use the confirmed upload layout and the public SDK's real Docker-save stream.
	id := uuid.NewString()
	key := "logs/2026/01/" + id + ".log"
	upload := uuid.NewString()
	body, err := src.ImageSave(ctx, []string{ref})
	if err != nil {
		t.Fatal(err)
	}
	m.Archive, err = imagearchive.Receive(ctx, dir, upload, body, 64<<20)
	body.Close()
	if err != nil || len(m.Archive.Images) != 1 || m.Archive.Images[0].ImageID != srcImage.ID || !slices.Contains(m.Archive.Images[0].Tags, ref) {
		t.Fatal("inspect real docker save", err, m.Archive)
	}
	stat, err := imagearchive.Verify(ctx, dir, upload, m.Archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = imagearchive.Retain(dir, upload, id, key, stat); err != nil {
		t.Fatal(err)
	}
	imagearchive.Release(dir, upload)
	job := &taskworker.Job{ID: id, LogKey: key}
	defer dst.ImageRemove(context.Background(), ref, client.ImageRemoveOptions{})
	if err = q.importImages(ctx, dst, m, job, dir, server, func(context.Context) error { return nil }, evidence); err != nil {
		t.Fatal("upload to second daemon", err)
	}
	if err = os.Truncate(filepath.Join(dir, key+".image-import.tar"), m.Archive.SizeBytes-1); err != nil {
		t.Fatal(err)
	}
	if err = q.importImages(ctx, dst, m, job, dir, server, func(context.Context) error { return nil }, evidence); err == nil {
		t.Fatal("truncated upload accepted")
	}
	cleanup := fleetResource{Engine: info.Info.ID, Kind: "image", Name: srcImage.ID, Identity: m.DeletionIdentity}
	if got := inspectFleetResource(ctx, src, cleanup); got.Status != "PRESENT" {
		t.Fatal("missing original resource", got)
	}
	if got := inspectFleetResource(ctx, dst, cleanup); got.Status != "UNKNOWN" {
		t.Fatal("accepted evidence from another daemon", got)
	}
	if err = q.deleteReviewedImage(ctx, src, m, server, evidence, func(*request) error { return ctx.Err() }); err != nil {
		t.Fatal("delete", err)
	}
	if got := inspectFleetResource(ctx, src, cleanup); got.Status != "ABSENT" {
		t.Fatal("missing post-deletion evidence", got)
	}
	if _, err = src.ImageInspect(ctx, os.Getenv("TEST_DOCKER_IMAGE")); err != nil {
		t.Fatal("unrelated image removed")
	}
}
