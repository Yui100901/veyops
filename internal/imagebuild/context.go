package imagebuild

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

const MaxContext = 1 << 30

type ContextReceipt struct {
	SHA256 string `json:"contextSha"`
	Source string `json:"sourceDigest"`
	Bytes  int64  `json:"bytes"`
}

type bounded struct {
	ctx context.Context
	dst io.Writer
	n   int64
}

func (w *bounded) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(b)) > MaxContext-w.n {
		return 0, errors.New("构建上下文超过 1 GiB，请调整 .dockerignore")
	}
	n, err := w.dst.Write(b)
	w.n += int64(n)
	return n, err
}
func readControl(root *os.Root, name string) ([]byte, error) {
	f, err := archivefile.Open(root, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("构建控制文件必须为不超过 1 MiB 的文本")
	}
	return data, nil
}

var (
	buildkit        = regexp.MustCompile(`(?im)^\s*#\s*syntax\s*=|^\s*(?:RUN|ADD|COPY|FROM)\s+(?:[^\n]*\s)?--(?:mount|secret|ssh|link|platform|exclude|parents|checksum)(?:=|\s)|^\s*(?:RUN|COPY)\s+<<`)
	copyInstruction = regexp.MustCompile(`(?i)^\s*(?:COPY|ADD)\s+(.+)$`)
	copyFlags       = regexp.MustCompile(`(?i)^(?:(?:--chown|--chmod)=\S+\s+)*`)
	words           = regexp.MustCompile(`^[\w./@+% :\t-]+$`)
)

func neededFiles(text string) map[string]bool {
	out := map[string]bool{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, line := range strings.Split(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		match := copyInstruction.FindStringSubmatch(line)
		if len(match) == 0 {
			continue
		}
		args := copyFlags.ReplaceAllString(strings.TrimSpace(match[1]), "")
		if strings.HasPrefix(args, "--") {
			continue
		}
		var tokens []string
		if strings.HasPrefix(args, "[") {
			if json.Unmarshal([]byte(args), &tokens) != nil {
				continue
			}
		} else if words.MatchString(args) {
			tokens = strings.Fields(args)
		}
		for i := 0; i+1 < len(tokens); i++ {
			s := path.Clean(strings.Trim(tokens[i], "/"))
			if s != "." && !strings.HasPrefix(s, "..") && !strings.ContainsAny(s, "\\$*?[]:") {
				out[s] = true
			}
		}
	}
	return out
}

// Prepare constructs the exact bytes sent to Engine. Branch names and tar
// timestamps must not be able to change those bytes after confirmation.
func Prepare(ctx context.Context, dir, file string, dst io.Writer) (ContextReceipt, error) {
	var result ContextReceipt
	if !fs.ValidPath(file) || file == "." || strings.Contains(file, "\\") {
		return result, errors.New("无效的 Dockerfile 路径")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	data, err := readControl(root, file)
	if err != nil || len(data) == 0 {
		return result, errors.New("Dockerfile 缺失或不可读")
	}
	if buildkit.Match(data) {
		return result, errors.New("Dockerfile 需要 BuildKit 专用功能，目前仅支持 Engine 经典构建器")
	}
	required := neededFiles(string(data))
	ignore := file + ".dockerignore"
	rules, err := readControl(root, ignore)
	if errors.Is(err, fs.ErrNotExist) {
		ignore = ".dockerignore"
		rules, err = readControl(root, ignore)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return result, errors.New("无法读取 .dockerignore")
	}
	patterns, err := ignorefile.ReadAll(bytes.NewReader(rules))
	if err != nil || len(patterns) > 4096 {
		return result, errors.New("无法读取 .dockerignore 规则")
	}
	matcher, err := patternmatcher.New(patterns)
	if err != nil {
		return result, errors.New("无效的 .dockerignore 规则")
	}
	sum, source := sha256.New(), sha256.New()
	out := &bounded{ctx: ctx, dst: io.MultiWriter(dst, sum)}
	tw := tar.NewWriter(out)
	records := json.NewEncoder(source)
	records.SetEscapeHTML(false)
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		count++
		if count > 200000 || len(name) > 4096 || !utf8.ValidString(name) || strings.Contains(name, "\\") {
			return fs.ErrInvalid
		}
		if d.Name() == ".git" || d.Name() == ".veyops" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		excluded, err := matcher.MatchesOrParentMatches(name)
		if err != nil {
			return errors.New("无效的 .dockerignore 规则")
		}
		if excluded && name != file && name != ignore {
			return nil
		}
		for current := name; current != "."; current = path.Dir(current) {
			delete(required, current)
		}
		local := filepath.FromSlash(name)
		info, err := root.Lstat(local)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		kind, value := "directory", ""
		switch {
		case info.IsDir():
			h.Typeflag = tar.TypeDir
		case info.Mode()&os.ModeSymlink != 0:
			if name == file || name == ignore {
				return fs.ErrInvalid
			}
			link, err := root.Readlink(local)
			if err != nil || filepath.IsAbs(link) || !utf8.ValidString(link) {
				return fs.ErrInvalid
			}
			if _, err = root.Stat(local); err != nil {
				return errors.New("构建目录中存在无效链接或指向目录外的链接")
			}
			h.Typeflag = tar.TypeSymlink
			h.Linkname = filepath.ToSlash(link)
			kind, value = "symlink", h.Linkname
		case info.Mode().IsRegular():
			h.Typeflag = tar.TypeReg
			h.Size = info.Size()
		default:
			return errors.New("构建上下文包含特殊文件")
		}
		if err = tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			f, err := archivefile.Open(root, local)
			if err != nil {
				return err
			}
			defer f.Close()
			digest := sha256.New()
			n, err := io.Copy(io.MultiWriter(tw, digest), f)
			if err != nil {
				return err
			}
			after, err := f.Stat()
			if err != nil || n != h.Size || !os.SameFile(info, after) || !after.ModTime().Equal(info.ModTime()) {
				return errors.New("构建文件在读取期间发生变化")
			}
			kind, value = "file", hex.EncodeToString(digest.Sum(nil))
			if name == file && sha256.Sum256(data) != [32]byte(digest.Sum(nil)) || name == ignore && sha256.Sum256(rules) != [32]byte(digest.Sum(nil)) {
				return fs.ErrInvalid
			}
		}
		return records.Encode([]any{name, h.Mode, kind, value})
	})
	if err != nil {
		return result, err
	}
	if len(required) > 0 {
		return result, fmt.Errorf("Dockerfile 引用的 %d 项文件缺失或被忽略", len(required))
	}
	if err = tw.Close(); err != nil {
		return result, err
	}
	result.SHA256 = hex.EncodeToString(sum.Sum(nil))
	result.Source = hex.EncodeToString(source.Sum(nil))
	result.Bytes = out.n
	return result, nil
}
