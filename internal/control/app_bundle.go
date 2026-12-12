package control

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

const appFileLimit = 1 << 30

var errAppPackage = errors.New("invalid application package")
var appFile = regexp.MustCompile(`^(image-[0-9]{1,2}\.tgz|volume-[0-9]{1,2}\.tar)$`)

func appWorkDir() (string, error) {
	root := filepath.Join(taskLogDir(), "app-transfers")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return "", errAppPackage
	}
	return os.MkdirTemp(root, "work-")
}

type appReader struct {
	ctx context.Context
	io.Reader
}

func (r appReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func checkAppSignature(m object, sig string) (string, error) {
	state := "未签名"
	if sig != "" {
		state = "未配置信任公钥"
		if os.Getenv("VEYOPS_APP_TRUSTED_KEY") != "" {
			opts, err := mediaOpenOptions(nil, 1)
			if err != nil {
				return "", err
			}
			b, err := base64.StdEncoding.DecodeString(sig)
			if err != nil || !ed25519.Verify(opts.TrustedKey, []byte(selectionHash(m)), b) {
				return "", errAppPackage
			}
			state = "已验证"
		}
	}
	if os.Getenv("VEYOPS_APP_REQUIRE_SIGNATURE") == "1" && state != "已验证" {
		return "", errAppPackage
	}
	return state, nil
}

// Metadata and archive names are recomputed from the validated manifest.
// The tar reader never extracts caller-provided paths or follows links.
func unpackApp(ctx context.Context, plain []byte, dir string) (object, string, error) {
	if len(plain) > packageLimit || len(plain) < 1024 || len(plain)%512 != 0 || !bytes.Equal(plain[len(plain)-1024:], make([]byte, 1024)) {
		return nil, "", errAppPackage
	}
	input := bytes.NewReader(plain)
	tr := tar.NewReader(appReader{ctx, input})
	files := map[string]object{}
	var envelope object
	var compose string
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > appFileLimit || files[header.Name] != nil || len(files) >= 86 {
			return nil, "", errAppPackage
		}
		name := header.Name
		if name == "manifest.json" || name == "compose.yaml" {
			if header.Size > 2<<20 {
				return nil, "", errAppPackage
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, "", err
			}
			if name == "compose.yaml" {
				compose = string(b)
			} else if json.Unmarshal(b, &envelope) != nil {
				return nil, "", errAppPackage
			}
			files[name] = object{}
			continue
		}
		if !appFile.MatchString(name) {
			return nil, "", errAppPackage
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, "", err
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h), tr)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, "", err
		}
		files[name] = object{"file": name, "bytes": n, "sha256": fmt.Sprintf("%x", h.Sum(nil))}
	}
	for _, b := range plain[len(plain)-input.Len():] {
		if b != 0 {
			return nil, "", errAppPackage
		}
	}
	m := obj(envelope["manifest"])
	if err := validateAppManifest(m); err != nil {
		return nil, "", err
	}
	state, err := checkAppSignature(m, field(envelope, "signature"))
	if err != nil {
		return nil, "", err
	}
	if compose != appComposeText(m) {
		return nil, "", errAppPackage
	}
	delete(files, "manifest.json")
	delete(files, "compose.yaml")
	for _, kind := range []string{"images", "volumes"} {
		for _, item := range items(m[kind]) {
			row := obj(item)
			if row["archive"] == nil {
				continue
			}
			archive := obj(row["archive"])
			name := field(archive, "file")
			if files[name] == nil || jsJSON(archive) != jsJSON(files[name]) {
				return nil, "", errAppPackage
			}
			delete(files, name)
			f, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				return nil, "", err
			}
			if kind == "images" {
				err = checkAppImage(ctx, dir, f, row)
			} else {
				var tree object
				tree, err = appVolumeTree(ctx, f)
				if err == nil && jsJSON(tree) != jsJSON(row["tree"]) {
					err = errAppPackage
				}
			}
			f.Close()
			if err != nil {
				return nil, "", err
			}
		}
	}
	if len(files) != 0 {
		return nil, "", errAppPackage
	}
	return m, state, nil
}

func (q *request) openAppPackage(ctx context.Context, id, dir string) (object, error) {
	if uuid.Validate(id) != nil || q.api.Vault == nil {
		return nil, errAppPackage
	}
	var size int64
	var summary, state string
	if err := q.row("select bytes,summary_json,signature from docker_app_packages where id=?", id).Scan(&size, &summary, &state); err != nil {
		return nil, err
	}
	root, err := archivefile.Directory(taskLogDir(), "app-transfers")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	src, err := archivefile.Open(root, id+".veyapp")
	if err != nil {
		return nil, err
	}
	defer src.Close()
	m, got, _, err := readAppPackage(ctx, src, dir, q.api.Vault, nil)
	if err != nil {
		return nil, err
	}
	info, err := src.Stat()
	var expected object
	if err != nil || info.Size() != size || state == "已验证" && got != state || json.Unmarshal([]byte(summary), &expected) != nil || jsJSON(appSummary(m)) != jsJSON(expected) {
		return nil, errAppPackage
	}
	return m, nil
}

// Read to a new private inode. Re-encrypt successful imports with a fresh
// package key and the installation key before linking into the catalog.
func readAppPackage(ctx context.Context, src io.Reader, dir string, from, to *secrets.Vault) (object, string, string, error) {
	f, err := os.CreateTemp(dir, "staged-")
	if err != nil {
		return nil, "", "", err
	}
	defer f.Close()
	if to == nil {
		defer os.Remove(f.Name())
	}
	free, err := tempFreeBytes(ctx, dir)
	if err != nil {
		return nil, "", "", err
	}
	limit := min(int64(packageLimit+4096), (free-mediaFreeReserve)/4)
	n, err := io.Copy(f, io.LimitReader(appReader{ctx, src}, limit+1))
	if err != nil {
		return nil, "", "", err
	}
	if n > limit {
		return nil, "", "", errMediaSpace
	}
	if n < secrets.PackageHeaderSize+16 {
		return nil, "", "", errAppPackage
	}
	var m object
	var state string
	err = withPackageBuffer(f, int(n), func(buf []byte) error {
		plain, err := from.OpenPackage(buf)
		if err != nil {
			return err
		}
		m, state, err = unpackApp(ctx, plain, dir)
		if err != nil {
			return err
		}
		if to != nil {
			return to.SealPackage(buf)
		}
		return nil
	})
	return m, state, f.Name(), err
}

func (q *request) sealApp(ctx context.Context, dir string, manifest object) (object, string, string, error) {
	if q.api.Vault == nil {
		return nil, "", "", errAppPackage
	}
	var m object
	if json.Unmarshal([]byte(encode(manifest)), &m) != nil || validateAppManifest(m) != nil {
		return nil, "", "", errAppPackage
	}
	envelope := object{"manifest": m}
	if key := os.Getenv("VEYOPS_APP_SIGNING_KEY"); key != "" {
		block, _ := pem.Decode([]byte(strings.ReplaceAll(key, "\\n", "\n")))
		if block == nil {
			return nil, "", "", errAppPackage
		}
		pk, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		private, ok := pk.(ed25519.PrivateKey)
		if err != nil || !ok {
			return nil, "", "", errAppPackage
		}
		envelope["signature"] = base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(selectionHash(m))))
	}
	f, err := os.CreateTemp(dir, "sealed-")
	if err != nil {
		return nil, "", "", err
	}
	defer f.Close()
	if _, err = f.Write(make([]byte, secrets.PackageHeaderSize)); err != nil {
		return nil, "", "", err
	}
	w := tar.NewWriter(f)
	add := func(name string, n int64, r io.Reader) error {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: n, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(w, appReader{ctx, r})
		return err
	}
	for name, content := range map[string]string{"manifest.json": jsJSON(envelope), "compose.yaml": appComposeText(m)} {
		if err = add(name, int64(len(content)), strings.NewReader(content)); err != nil {
			return nil, "", "", err
		}
	}
	var total int64
	for _, kind := range []string{"images", "volumes"} {
		for _, item := range items(m[kind]) {
			archive := obj(obj(item)["archive"])
			if archive == nil {
				continue
			}
			name := field(archive, "file")
			n := int64(archive["bytes"].(float64))
			total += n
			if total > packageLimit {
				return nil, "", "", errMediaSpace
			}
			src, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				return nil, "", "", err
			}
			err = add(name, n, src)
			src.Close()
			if err != nil {
				return nil, "", "", err
			}
		}
	}
	if err = w.Close(); err != nil {
		return nil, "", "", err
	}
	if _, err = f.Write(make([]byte, 16)); err != nil {
		return nil, "", "", err
	}
	st, err := f.Stat()
	if err != nil || st.Size() > packageLimit+96 {
		return nil, "", "", errAppPackage
	}
	check, err := os.MkdirTemp(dir, "verify-")
	if err != nil {
		return nil, "", "", err
	}
	defer os.RemoveAll(check)
	var state string
	err = withPackageBuffer(f, int(st.Size()), func(buf []byte) error {
		var err error
		m, state, err = unpackApp(ctx, buf[80:len(buf)-16], check)
		if err != nil {
			return err
		}
		return q.api.Vault.SealPackage(buf)
	})
	return m, state, f.Name(), err
}
