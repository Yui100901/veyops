package control

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
)

const packagePreviewPath = "app-transfers/packages/media-preview"
const packageLimit = 4 << 30
const mediaFreeReserve int64 = 64 << 20

var partSuffix = regexp.MustCompile(`\.part-[0-9]{3,}$`)

var errMediaSpace = errors.New("insufficient temporary space")

type stagedMedia struct {
	path         string
	password     []byte
	bytes        int64
	archiveBytes int64 // Excludes the split-set descriptor.
}

// An upload, a joined split archive and decrypted plaintext can coexist with
// the extracted files. Never pass zero to the SDK (zero selects its default).
func (m stagedMedia) expandedLimit(budget int64) (int64, error) {
	remaining := budget - m.bytes
	name := strings.ToLower(filepath.Base(m.path))
	if base, split := strings.CutSuffix(name, ".part-001"); split {
		remaining -= m.archiveBytes
		name = base
	}
	if strings.HasSuffix(name, ".enc") {
		remaining -= m.archiveBytes
	}
	if remaining <= 0 {
		return 0, errMediaSpace
	}
	return min(remaining, packageLimit), nil
}

func stageMedia(reader *multipart.Reader, dir string, budget int64) (stagedMedia, error) {
	var staged stagedMedia
	names := map[string]bool{}
	var first string
	for {
		p, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return staged, err
		}
		if p.FormName() == "passphrase" && staged.password == nil {
			staged.password, err = io.ReadAll(io.LimitReader(p, 1025))
			if err != nil || len(staged.password) > 1024 {
				return staged, errors.New("解密口令过长")
			}
			continue
		}
		_, attrs, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		name := attrs["filename"]
		if err != nil || p.FormName() != "media" || !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\:") || name == "." || len(name) > 200 || len(names) >= 257 || names[name] {
			return staged, errors.New("离线包文件名或数量无效")
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return staged, err
		}
		remaining := budget - staged.bytes
		n, err := io.Copy(f, io.LimitReader(p, remaining))
		staged.bytes += n
		if !strings.HasSuffix(name, ".parts.json") {
			staged.archiveBytes += n
		}
		if err == nil && n == remaining {
			// Inspect the next byte without writing past the allowance.
			if _, extra := io.CopyN(io.Discard, p, 1); extra == nil {
				err = errMediaSpace
			} else if !errors.Is(extra, io.EOF) {
				err = extra
			}
		}
		closeErr := f.Close()
		if err != nil {
			return staged, err
		}
		if closeErr != nil {
			return staged, closeErr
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
		return staged, errors.New("请选择完整归档或首卷与全部分卷")
	}
	if len(names) > 1 {
		base := strings.TrimSuffix(first, ".part-001")
		for n := range names {
			if n != base+".parts.json" && (!partSuffix.MatchString(n) || partSuffix.ReplaceAllString(n, "") != base) {
				return staged, errors.New("请选择同一套分卷")
			}
		}
	}
	staged.path = filepath.Join(dir, first)
	return staged, nil
}

func mediaOpenOptions(password []byte, expandedLimit int64) (bundle.OpenOptions, error) {
	opts := bundle.OpenOptions{MaxArchiveBytes: packageLimit, MaxExpandedBytes: expandedLimit, MaxParts: 256, Passphrase: password}
	if trust := os.Getenv("VEYOPS_APP_TRUSTED_KEY"); trust != "" {
		block, _ := pem.Decode([]byte(strings.ReplaceAll(trust, "\\n", "\n")))
		if block == nil {
			return opts, errors.New("信任公钥无效")
		}
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		pub, ok := key.(ed25519.PublicKey)
		if err != nil || !ok {
			return opts, errors.New("需要 Ed25519 信任公钥")
		}
		opts.TrustedKey = pub
	} else if os.Getenv("VEYOPS_APP_REQUIRE_SIGNATURE") == "1" {
		return opts, errors.New("平台要求可信签名，请配置信任公钥")
	}
	return opts, nil
}

func previewMedia(ctx context.Context, source string, password []byte, expandedLimit int64) (object, error) {
	opts, err := mediaOpenOptions(password, expandedLimit)
	if err != nil {
		return nil, err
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
		containers = append(containers, object{"name": name, "image": inspect.Config.Image, "embeddedImage": entry.ImageArchive != "", "binds": binds, "volumes": vols, "networks": nets, "ports": restore.PortBindings(inspect), "publishedPorts": packagePublishedPorts(inspect)})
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
	if errors.Is(err, syscall.ENOSPC) {
		return nil, reject(507, "临时文件系统空间耗尽")
	}
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	available, err := tempFreeBytes(q.Context(), dir)
	if err != nil {
		return nil, reject(503, "无法读取临时目录的可用空间")
	}
	// Both archive slots can admit a preview before either starts writing.
	budget := (available - mediaFreeReserve) / int64(cap(q.api.archiveSlots))
	if budget <= 0 {
		return nil, reject(507, "离线包预检临时空间不足")
	}
	media, err := stageMedia(reader, dir, budget)
	var large *http.MaxBytesError
	if errors.Is(err, errMediaSpace) || errors.Is(err, syscall.ENOSPC) {
		return nil, reject(507, "临时空间不足，无法暂存上传文件")
	}
	if errors.As(err, &large) {
		return nil, reject(413, "归档超过上传限制")
	}
	if err != nil {
		return nil, reject(400, "文件名、分卷或上传内容无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 10*time.Minute)
	defer cancel()
	limit, err := media.expandedLimit(budget)
	if err != nil {
		return nil, reject(507, "临时空间不足，无法拼接、解密或展开归档")
	}
	result, err := previewMedia(ctx, media.path, media.password, limit)
	switch {
	case err == nil:
		return result, nil
	case errors.Is(err, syscall.ENOSPC):
		return nil, reject(507, "临时文件系统空间耗尽")
	case errors.Is(err, bundle.ErrLimit):
		return nil, reject(422, fmt.Sprintf("归档超过预检限制，本次展开预算为 %d 字节", limit))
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
