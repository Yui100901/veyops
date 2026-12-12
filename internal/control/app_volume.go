package control

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

func checkAppImage(ctx context.Context, dir string, r io.Reader, row object) error {
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer z.Close()
	f, err := os.CreateTemp(dir, "image-raw-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(appReader{ctx, z}, 2*appFileLimit+1))
	if err != nil || n > 2*appFileLimit {
		return errAppPackage
	}
	list, err := imagearchive.InspectSave(ctx, f, n)
	if err != nil || len(list) != 1 || list[0].ImageID != row["id"] || list[0].Platform != row["platform"] {
		return errAppPackage
	}
	return nil
}

// Compare the directory tree without extracting untrusted paths. Match the
// TS receipt format, including the optional Docker root directory entry.
func appVolumeTree(ctx context.Context, r io.Reader) (object, error) {
	input := &io.LimitedReader{R: appReader{ctx, r}, N: appFileLimit + 1}
	tr := tar.NewReader(input)
	entries := map[string][]any{}
	names := []string{}
	files, dirs := 0, 0
	var size int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimRight(h.Name, "/")
		for strings.HasPrefix(name, "./") {
			name = strings.TrimPrefix(name, "./")
		}
		if name == "" {
			name = "."
		}
		if path.IsAbs(h.Name) || strings.ContainsRune(name, '\\') || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || len(name) >= 1024 || !utf8.ValidString(name) || entries[name] != nil || len(entries) >= 100000 || h.Uid < 0 || h.Gid < 0 || h.Mode&07000 != 0 {
			return nil, errAppPackage
		}
		for k := range h.PAXRecords {
			k = strings.ToLower(k)
			if strings.Contains(k, "xattr") || strings.Contains(k, "acl") || strings.Contains(k, "sparse") {
				return nil, errAppPackage
			}
		}
		kind := "file"
		switch h.Typeflag {
		case tar.TypeReg:
			if name == "." {
				return nil, errAppPackage
			}
			files++
			size += h.Size
		case tar.TypeDir:
			if h.Size != 0 {
				return nil, errAppPackage
			}
			kind = "directory"
			if name != "." {
				dirs++
			}
		default:
			return nil, errAppPackage
		}
		hash := sha256.New()
		n, err := io.Copy(hash, tr)
		if err != nil || n != h.Size {
			return nil, errAppPackage
		}
		entries[name] = []any{kind, h.Mode & 0777, h.Uid, h.Gid, n, fmt.Sprintf("%x", hash.Sum(nil))}
		names = append(names, name)
	}
	// Docker may continue reading tar records after the end marker. Never
	// accept a hidden second archive or a stream larger than the agreed limit.
	var buf [32768]byte
	for {
		n, err := input.Read(buf[:])
		for _, b := range buf[:n] {
			if b != 0 {
				return nil, errAppPackage
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if input.N == 0 || (appFileLimit+1-input.N)%512 != 0 || appFileLimit+1-input.N < 1024 {
		return nil, errAppPackage
	}
	slices.Sort(names)
	sorted := make([]any, 0, len(names))
	for _, name := range names {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if row := entries[parent]; row != nil && row[0] == "file" {
				return nil, errAppPackage
			}
		}
		sorted = append(sorted, []any{name, entries[name]})
	}
	return object{"files": files, "directories": dirs, "bytes": size, "digest": selectionHash(sorted)}, nil
}

// This temporary container is never started. Confirm its label, state, image
// and mount both before using it and before non-forced removal.
func appVolumeHelper(ctx context.Context, c *client.Client, owner, volume, image string, write bool, verify func() error, run func(id, path string) error) (err error) {
	if uuid.Validate(owner) != nil || !appResourceName.MatchString(volume) || !dockerinventory.ImageID.MatchString(image) {
		return errAppPackage
	}
	if err = verify(); err != nil {
		return err
	}
	target := "/veyops-" + uuid.NewString()
	label := "helper-" + owner
	options := client.ContainerCreateOptions{Name: "veyops-xfer-" + uuid.NewString(), Config: &container.Config{
		Image: image, User: "0:0", Entrypoint: []string{"/bin/false"}, Healthcheck: &container.HealthConfig{Test: []string{"NONE"}}, Labels: map[string]string{transferOwnerLabel: label},
	}, HostConfig: &container.HostConfig{NetworkMode: "none", ReadonlyRootfs: true, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: target, ReadOnly: !write, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}}}}
	created, err := c.ContainerCreate(ctx, options)
	if err != nil || !dockerinventory.ContainerID.MatchString(created.ID) {
		return uncertainImage("临时卷容器创建结果待核实")
	}
	check := func() error {
		if err := verify(); err != nil {
			return err
		}
		info, e := c.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
		h := info.Container
		if e != nil || h.ID != created.ID || h.Image != image || h.Config == nil || h.Config.Labels[transferOwnerLabel] != label || h.State == nil || h.State.Status != "created" || h.State.Running || h.HostConfig == nil || !h.HostConfig.ReadonlyRootfs {
			return errAppPackage
		}
		for _, m := range h.Mounts {
			if m.Type == "volume" && m.Name == volume && m.RW == write && m.Destination == target {
				return nil
			}
		}
		return errAppPackage
	}
	if err = check(); err != nil {
		return err
	}
	err = run(created.ID, target)
	if e := check(); e != nil {
		return errors.Join(err, e)
	}
	_, e := c.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{RemoveVolumes: true})
	return errors.Join(err, e)
}
