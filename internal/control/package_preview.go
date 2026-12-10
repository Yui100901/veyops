package control

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
)

const packagePreviewPath = "app-transfers/packages/media-preview"
const packageLimit = 4 << 30

var partSuffix = regexp.MustCompile(`\.part-[0-9]{3,}$`)

func stageMedia(reader *multipart.Reader, dir string) (string, []byte, error) {
	names := map[string]bool{}
	var password []byte
	var first string
	for {
		p, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, err
		}
		if p.FormName() == "passphrase" && password == nil {
			password, err = io.ReadAll(io.LimitReader(p, 1025))
			if err != nil || len(password) > 1024 {
				return "", nil, errors.New("解密口令过长")
			}
			continue
		}
		_, attrs, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		name := attrs["filename"]
		if err != nil || p.FormName() != "media" || !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\:") || name == "." || len(name) > 200 || len(names) >= 257 || names[name] {
			return "", nil, errors.New("离线包文件名或数量无效")
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return "", nil, err
		}
		_, err = io.Copy(f, p)
		closeErr := f.Close()
		if err != nil {
			return "", nil, err
		}
		if closeErr != nil {
			return "", nil, closeErr
		}
		names[name] = true
		if strings.HasSuffix(name, ".part-001") {
			first = name
		}
	}
	if len(names) == 1 {
		for name := range names {
			first = name
		}
	}
	if first == "" {
		return "", nil, errors.New("请选择完整归档或首卷与全部分卷")
	}
	if len(names) > 1 {
		base := strings.TrimSuffix(first, ".part-001")
		for n := range names {
			if n != base+".parts.json" && (!partSuffix.MatchString(n) || partSuffix.ReplaceAllString(n, "") != base) {
				return "", nil, errors.New("请选择同一套分卷")
			}
		}
	}
	return filepath.Join(dir, first), password, nil
}

func previewMedia(ctx context.Context, source string, password []byte) (object, error) {
	opts := bundle.OpenOptions{MaxArchiveBytes: packageLimit, MaxExpandedBytes: packageLimit, MaxParts: 256, Passphrase: password}
	if trust := os.Getenv("VEYOPS_APP_TRUSTED_KEY"); trust != "" {
		block, _ := pem.Decode([]byte(strings.ReplaceAll(trust, "\\n", "\n")))
		if block == nil {
			return nil, errors.New("信任公钥无效")
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		pub, ok := key.(ed25519.PublicKey)
		if err != nil || !ok {
			return nil, errors.New("需要 Ed25519 信任公钥")
		}
		opts.TrustedKey = pub
	} else if os.Getenv("VEYOPS_APP_REQUIRE_SIGNATURE") == "1" {
		return nil, errors.New("平台要求可信签名，请配置信任公钥")
	}
	a, err := bundle.Open(ctx, source, opts)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	dry := restore.Options{DryRun: true}
	if err = restore.ValidateManifest(a.Dir, a.Manifest, dry); err != nil {
		return nil, err
	}
	var containers []object
	for _, entry := range a.Manifest.Containers {
		dir, err := bundle.EntryDir(a.Dir, entry)
		if err != nil {
			return nil, err
		}
		inspect, err := bundle.ReadContainer(dir, entry)
		if err != nil {
			return nil, err
		}
		name, err := restore.TargetName(entry, inspect, dry)
		if err != nil {
			return nil, err
		}
		binds := []string{}
		for _, mount := range inspect.Mounts {
			if string(mount.Type) == "bind" {
				binds = append(binds, mount.Source)
			}
		}
		vols := []string{}
		nets := []string{}
		for _, v := range entry.Volumes {
			vols = append(vols, v.Name)
		}
		for _, n := range entry.Networks {
			nets = append(nets, n.Name)
		}
		containers = append(containers, object{"name": name, "image": inspect.Config.Image, "binds": binds, "volumes": vols, "networks": nets, "ports": restore.PortBindings(inspect)})
	}
	signature := "未签名"
	if opts.TrustedKey != nil {
		signature = a.Signature
	} else if _, err := os.Stat(filepath.Join(a.Dir, "checksums.txt.sig")); err == nil {
		signature = "已签名，未配置信任公钥"
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return object{"platform": a.Manifest.SourcePlatform, "containers": containers, "volumePayloads": []string{}, "signature": signature}, nil
}

func (q *request) previewPackage() (any, error) {
	select {
	case q.api.archiveSlots <- struct{}{}:
	default:
		return nil, reject(429, "其他归档正在校验")
	}
	defer func() { <-q.api.archiveSlots }()
	reader, err := q.MultipartReader()
	if err != nil {
		return nil, reject(400, "请上传归档或分卷文件")
	}
	dir, err := os.MkdirTemp("", "veyops-media-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	source, password, err := stageMedia(reader, dir)
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return nil, reject(413, "归档超过上传限制")
	}
	if err != nil {
		return nil, reject(400, "文件名、分卷或上传内容无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 10*time.Minute)
	defer cancel()
	result, err := previewMedia(ctx, source, password)
	switch {
	case err == nil:
		return result, nil
	case errors.Is(err, bundle.ErrPart):
		return nil, reject(422, "分卷缺失或校验失败")
	case errors.Is(err, bundle.ErrChecksum):
		return nil, reject(422, "归档校验和不匹配或缺失")
	case errors.Is(err, bundle.ErrSignature):
		return nil, reject(422, "签名缺失或无法通过信任公钥验证")
	case errors.Is(err, bundle.ErrDecryption):
		return nil, reject(422, "解密失败，请核对口令和归档")
	default:
		return nil, reject(422, "无法验证归档，请检查清单、路径、容量和签名配置")
	}
}
