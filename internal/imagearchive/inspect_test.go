package imagearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type saveMember struct {
	name    string
	content []byte
	kind    byte
}

func saveTar(t *testing.T, members ...saveMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, m := range members {
		if err := w.WriteHeader(&tar.Header{Name: m.name, Typeflag: m.kind, Mode: 0600, Size: int64(len(m.content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(m.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleSave(t *testing.T, modern bool) []saveMember {
	t.Helper()
	marshal := func(x any) []byte {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	digest := func(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }
	layer := saveTar(t, saveMember{"srv/app", []byte("hello"), tar.TypeReg})
	config := marshal(map[string]any{"os": "linux", "architecture": "amd64", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{digest(layer)}}})
	id := digest(config)
	top := strings.Repeat("3", 64)
	name, path := id[7:]+".json", top+"/layer.tar"
	if modern {
		layer = gzipBytes(t, layer)
		name, path = blobName(id), blobName(digest(layer))
	}
	save := []saveMember{
		{"manifest.json", marshal([]saveManifest{{Config: name, Layers: []string{path}, RepoTags: []string{"sample:v1", "docker.io/library/sample:v1"}}}), tar.TypeReg},
		{name, config, tar.TypeReg}, {path, layer, tar.TypeReg},
	}
	if !modern {
		return append(save, saveMember{"repositories", marshal(map[string]any{"sample": map[string]string{"v1": top}}), tar.TypeReg})
	}
	desc := func(mt string, b []byte) map[string]any {
		return map[string]any{"digest": digest(b), "size": len(b), "mediaType": mt}
	}
	manifest := marshal(map[string]any{"schemaVersion": 2, "mediaType": oci.MediaTypeImageManifest, "config": desc(oci.MediaTypeImageConfig, config), "layers": []any{desc(oci.MediaTypeImageLayerGzip, layer)}})
	im := desc(oci.MediaTypeImageManifest, manifest)
	im["annotations"] = map[string]string{"io.containerd.image.name": "docker.io/library/sample:v1", oci.AnnotationRefName: "v1"}
	im["platform"] = map[string]string{"os": "linux", "architecture": "amd64"}
	return append(save,
		saveMember{blobName(digest(manifest)), manifest, tar.TypeReg},
		saveMember{"index.json", marshal(map[string]any{"schemaVersion": 2, "manifests": []any{im}}), tar.TypeReg},
		saveMember{"oci-layout", marshal(oci.ImageLayout{Version: "1.0.0"}), tar.TypeReg})
}

func TestArchiveManifestValidation(t *testing.T) {
	for _, modern := range []bool{false, true} {
		m := sampleSave(t, modern)
		data := saveTar(t, m...)
		img, err := InspectSave(t.Context(), bytes.NewReader(data), int64(len(data)))
		if err != nil || len(img) != 1 || img[0].Platform != "linux/amd64" || len(img[0].Tags) != 1 || img[0].Tags[0] != "sample:v1" || img[0].ImageID != fmt.Sprintf("sha256:%x", sha256.Sum256(m[1].content)) {
			t.Fatal(modern, img, err)
		}
	}
	reject := func(label string, b []byte) {
		t.Helper()
		if _, err := InspectSave(t.Context(), bytes.NewReader(b), int64(len(b))); err == nil {
			t.Error("accepted", label)
		}
	}
	m := sampleSave(t, false)
	d := saveTar(t, m...)
	reject("truncated", d[:len(d)-512])
	reject("concatenated", append(d, d...))
	reject("missing layer", saveTar(t, m[:2]...))
	for _, extra := range []saveMember{{"../escape", nil, tar.TypeReg}, {"./manifest.json", nil, tar.TypeReg}, {"link", nil, tar.TypeSymlink}, {"a\\b", nil, tar.TypeReg}} {
		reject(extra.name, saveTar(t, append(m, extra)...))
	}
	modify := func(modern bool, index int, from, to string) {
		t.Helper()
		m := sampleSave(t, modern)
		before := m[index].content
		m[index].content = bytes.Replace(before, []byte(from), []byte(to), 1)
		if bytes.Equal(before, m[index].content) {
			t.Fatal("bad fixture", from)
		}
		reject(from, saveTar(t, m...))
	}
	modify(false, 0, "\"RepoTags\"", "\"repotags\"")
	modify(false, 0, "\"RepoTags\"", "\"RepoTags\":[],\"RepoTags\"")
	modify(false, 0, "sample:v1", "sample")
	modify(false, 1, "amd64", "arm64")
	modify(false, 2, "hello", "other")
	modify(false, 3, "sample", "other")
	modify(true, 3, "layers", "layerz")
	modify(true, 4, "sample:v1", "other:v2")
	modify(true, 4, "amd64", "arm64")
	modify(true, 5, "1.0.0", "3.0.0")
	if tag, err := canonicalTag("example.org/registry-1.docker.io/demo:v1"); err != nil || tag != "example.org/registry-1.docker.io/demo:v1" {
		t.Fatal(tag, err)
	}
}

func TestArchiveStaging(t *testing.T) {
	dir := t.TempDir()
	data := saveTar(t, sampleSave(t, true)...)
	gz := gzipBytes(t, data)
	budget := int64(len(data) + len(gz))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Receive(ctx, dir, uuid.NewString(), bytes.NewReader(data), budget); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Receive(t.Context(), dir, "../x", bytes.NewReader(data), budget); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if _, err := Receive(t.Context(), dir, uuid.NewString(), bytes.NewReader(gz), budget-1); !errors.Is(err, ErrSpace) {
		t.Fatal(err)
	}
	bad := bytes.Clone(gz)
	bad[len(bad)-2] ^= 1
	if _, err := Receive(t.Context(), dir, uuid.NewString(), bytes.NewReader(bad), budget); err == nil {
		t.Fatal("corrupt gzip")
	}
	if files, err := os.ReadDir(filepath.Join(dir, prefix)); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}

	id := uuid.NewString()
	a, err := Receive(t.Context(), dir, id, bytes.NewReader(gz), budget)
	if err != nil || a.SizeBytes != int64(len(gz)) || a.Checksum != fmt.Sprintf("%x", sha256.Sum256(gz)) {
		t.Fatal(a, err)
	}
	if err = SaveTicket(dir, id, "sealed"); err != nil {
		t.Fatal(err)
	}
	if err = SaveTicket(dir, id, "overwritten"); err == nil {
		t.Fatal("replaced ticket")
	}
	if got, e := Ticket(dir, id); e != nil || got != "sealed" {
		t.Fatal(got, e)
	}
	st, err := Verify(t.Context(), dir, id, a)
	if err != nil {
		t.Fatal(err)
	}
	task := uuid.NewString()
	key := "logs/2026/12/" + task + ".log"
	undo, err := Retain(dir, id, task, key, st)
	if err != nil {
		t.Fatal(err)
	}
	undo()
	if _, err = VerifiedUpload(t.Context(), dir, task, key, a.Checksum, a.SizeBytes); err == nil {
		t.Fatal("rollback kept archive")
	}
	if _, err = Retain(dir, id, task, key, st); err != nil {
		t.Fatal(err)
	}
	if err = Sweep(dir, time.Now().Add(PreviewLifetime+time.Second)); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, prefix)); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	file, err := VerifiedUpload(t.Context(), dir, task, key, a.Checksum, a.SizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got, err := io.ReadAll(file); err != nil || !bytes.Equal(got, gz) {
		t.Fatal(err, len(got))
	}
	for i := 0; i < 16; i++ {
		if _, err := Receive(t.Context(), dir, uuid.NewString(), bytes.NewReader(data), budget); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := Receive(t.Context(), dir, uuid.NewString(), bytes.NewReader(data), budget); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	if err = Sweep(dir, time.Now().Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, prefix)); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestArchiveAttestation(t *testing.T) {
	digest := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	bundle := func(subject, tag, kind string, corrupt bool) []byte {
		m := sampleSave(t, true)
		var idx struct {
			Schema    int              `json:"schemaVersion"`
			Manifests []map[string]any `json:"manifests"`
		}
		if err := json.Unmarshal(m[4].content, &idx); err != nil {
			t.Fatal(err)
		}
		if subject == "" {
			subject = idx.Manifests[0]["digest"].(string)
		}
		payload := []byte(`{"predicateType":"https://spdx.dev/Document"}`)
		cfg := marshal(map[string]any{"architecture": "unknown", "os": "unknown", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{digest(payload)}}})
		desc := func(data []byte, mt string) map[string]any {
			m = append(m, saveMember{blobName(digest(data)), data, tar.TypeReg})
			return map[string]any{"digest": digest(data), "size": len(data), "mediaType": mt}
		}
		body := marshal(map[string]any{"schemaVersion": 2, "mediaType": oci.MediaTypeImageManifest, "config": desc(cfg, oci.MediaTypeImageConfig), "layers": []any{desc(payload, kind)}})
		ref := desc(body, oci.MediaTypeImageManifest)
		ref["annotations"] = map[string]string{"vnd.docker.reference.type": "attestation-manifest", "vnd.docker.reference.digest": subject, oci.AnnotationRefName: tag}
		ref["platform"] = map[string]string{"architecture": "unknown", "os": "unknown"}
		idx.Manifests = append([]map[string]any{ref}, idx.Manifests...)
		m[4].content = marshal(idx)
		if corrupt {
			payload[1] ^= 1
		}
		return saveTar(t, m...)
	}
	const attestation = "application/vnd.in-toto+json"
	for i, data := range [][]byte{bundle("", "", attestation, false), bundle(digest(nil), "", attestation, false), bundle("", "hidden:v2", attestation, false), bundle("", "", oci.MediaTypeImageLayer, false), bundle("", "", attestation, true)} {
		out, err := InspectSave(t.Context(), bytes.NewReader(data), int64(len(data)))
		if i == 0 && (err != nil || len(out) != 1) || i != 0 && err == nil {
			t.Fatal(i, err, out)
		}
	}
}
