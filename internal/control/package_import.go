package control

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
	"github.com/moby/moby/api/types/container"
)

type importImage struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	Archive  struct {
		File   string `json:"file"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	} `json:"archive"`
}
type importNetwork struct {
	Driver   string `json:"driver"`
	Internal bool   `json:"internal"`
}
type importedMedia struct {
	Containers []container.InspectResponse `json:"containers"`
	Images     []importImage               `json:"images"`
	Networks   map[string]importNetwork    `json:"networks"`
	Volumes    map[string]string           `json:"volumes"`
}

// ImportMedia runs in the request's private working directory. Only projected package
// material survives archive.Close. No daemon is opened during registration.
func ImportMedia(ctx context.Context, dir, contentType string, input io.Reader) error {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return errors.New("invalid upload encoding")
	}
	staging, err := os.MkdirTemp(dir, "upload-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	free, err := tempFreeBytes(ctx, dir)
	if err != nil {
		return err
	}
	// Upload, SDK expansion, normalized media and subsequent sealed-package verification
	// share this filesystem; the two registration slots each retain room for copies.
	budget := (free - mediaFreeReserve) / 2
	if budget <= 0 {
		return errMediaSpace
	}
	media, err := stageMedia(multipart.NewReader(input, params["boundary"]), staging, min(budget, packageLimit))
	if err != nil {
		return err
	}
	limit, err := media.expandedLimit(budget)
	if err != nil || limit < 4 {
		return errMediaSpace
	}
	opts, err := mediaOpenOptions(media.password, limit/4)
	if err != nil {
		return err
	}
	a, err := bundle.Open(ctx, media.path, opts)
	if err != nil {
		return err
	}
	defer a.Close()
	if err = restore.ValidateManifest(a.Dir, a.Manifest, restore.Options{DryRun: true}); err != nil {
		return err
	}
	if len(a.Manifest.Containers) == 0 || len(a.Manifest.Containers) > 20 {
		return errors.New("unsupported container count")
	}
	m := importedMedia{Networks: map[string]importNetwork{}, Volumes: map[string]string{}}
	seen := map[string]bool{}
	for _, entry := range a.Manifest.Containers {
		if err = ctx.Err(); err != nil {
			return err
		}
		base, err := bundle.EntryDir(a.Dir, entry)
		if err != nil {
			return err
		}
		c, err := bundle.ReadContainer(base, entry)
		if err != nil {
			return err
		}
		if entry.ImageArchive == "" {
			return errors.New("embedded image required for platform registration")
		}
		file, err := bundle.Path(base, entry.ImageArchive)
		if err != nil {
			return err
		}
		digest, platform, err := bundle.ImageConfig(ctx, file, c)
		if err != nil {
			return err
		}
		if platform.OS != "linux" || platform.Architecture == "" {
			return errors.New("unsupported image platform")
		}
		c.Image = digest.String()
		if !seen[c.Image] {
			img := importImage{ID: c.Image, Platform: platform.OS + "/" + platform.Architecture}
			if platform.Variant != "" {
				img.Platform += "/" + platform.Variant
			}
			img.Archive.File = fmt.Sprintf("image-%d.tgz", len(m.Images))
			img.Archive.Bytes, img.Archive.SHA256, err = compressImportImage(file, filepath.Join(dir, img.Archive.File))
			if err != nil {
				return err
			}
			m.Images = append(m.Images, img)
			seen[c.Image] = true
		}
		for _, ref := range entry.Networks {
			n, err := bundle.ReadNetwork(base, ref)
			if err != nil {
				return err
			}
			value := importNetwork{n.Driver, n.Internal}
			prior, exists := m.Networks[n.Name]
			if n.Name != ref.Name || n.Driver != "bridge" || n.Scope != "local" || len(n.Options) > 0 || (exists && prior != value) {
				return errors.New("unsupported or inconsistent network")
			}
			m.Networks[n.Name] = value
		}
		for _, ref := range entry.Volumes {
			v, err := bundle.ReadVolume(base, ref)
			if err != nil {
				return err
			}
			if v.Name != ref.Name || v.Driver != "local" || len(v.Options) > 0 {
				return errors.New("unsupported volume configuration")
			}
			m.Volumes[v.Name] = v.Driver
		}
		m.Containers = append(m.Containers, c)
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > 16<<20 {
		return errors.New("container metadata exceeds limit")
	}
	return os.WriteFile(filepath.Join(dir, "dm-input.json"), data, 0600)
}

func compressImportImage(source, dest string) (int64, string, error) {
	in, err := os.Open(source)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<30 {
		return 0, "", errors.New("embedded image exceeds package limits")
	}
	out, err := os.OpenFile(dest, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	z := gzip.NewWriter(io.MultiWriter(out, h))
	_, copyErr := io.Copy(z, in)
	err = errors.Join(copyErr, z.Close(), out.Close())
	if err != nil {
		return 0, "", err
	}
	st, err = os.Stat(dest)
	if err != nil {
		return 0, "", err
	}
	return st.Size(), hex.EncodeToString(h.Sum(nil)), nil
}
