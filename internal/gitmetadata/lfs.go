package gitmetadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/gitcheckout"
	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
)

var (
	ErrLFSPointer = errors.New("LFS 指针或清单无效、超限或存在 .lfsconfig")
	ErrLFSRoute   = errors.New("LFS 仅允许已登记仓库的同源对象地址，禁止重定向、额外请求头和自定义端点")
	ErrLFSObject  = errors.New("LFS 对象不可用、内容不完整或仓库授权不足")
	lfsPointer    = regexp.MustCompile(`^version https://git-lfs\.github\.com/spec/v1\noid sha256:([a-f0-9]{64})\nsize (0|[1-9][0-9]*)\n?$`)
)

// Inspect small regular blobs only. No filters, submodules, executable
// configuration or network locations from repository content are used.
func (remote Repository) LFSPointers(ctx context.Context, sha string) (*gitcheckout.LFS, error) {
	if _, err := remote.lfsBase(); err != nil {
		return nil, err
	}
	manifest := &gitcheckout.LFS{Files: []gitcheckout.LFSFile{}}
	err := remote.read(ctx, sha, sha, 1, "", func(repo *git.Repository) error {
		c, e := repo.CommitObject(plumbing.NewHash(sha))
		if e != nil || c.Hash.String() != sha {
			return ErrLFSPointer
		}
		root, e := c.Tree()
		if e != nil || root.Validate() != nil {
			return ErrLFSPointer
		}
		w := object.NewTreeWalker(root, true, nil)
		defer w.Close()
		for i := 0; i < 100000; i++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name, v, e := w.Next()
			if e == io.EOF {
				if !manifest.Valid() {
					return ErrLFSPointer
				}
				return nil
			}
			if e != nil || strings.EqualFold(path.Base(name), ".lfsconfig") {
				return ErrLFSPointer
			}
			if v.Mode != filemode.Regular && v.Mode != filemode.Executable {
				continue
			}
			blob, e := repo.BlobObject(v.Hash)
			if e != nil {
				return ErrLFSPointer
			}
			if blob.Size > 1024 {
				continue
			}
			rd, e := blob.Reader()
			if e != nil {
				return ErrLFSPointer
			}
			raw, e := io.ReadAll(io.LimitReader(rd, 1025))
			rd.Close()
			if e != nil || int64(len(raw)) != blob.Size {
				return ErrLFSPointer
			}
			if !bytes.HasPrefix(raw, []byte("version https://git-lfs.github.com/spec/")) {
				continue
			}
			match := lfsPointer.FindSubmatch(raw)
			if len(match) != 3 || len(manifest.Files) >= gitcheckout.MaxLFSFiles {
				return ErrLFSPointer
			}
			size, e := strconv.ParseInt(string(match[2]), 10, 64)
			if e != nil {
				return ErrLFSPointer
			}
			pointer := sha256.Sum256(raw)
			manifest.Files = append(manifest.Files, gitcheckout.LFSFile{Path: name, OID: string(match[1]), Size: size, PointerSHA: hex.EncodeToString(pointer[:])})
		}
		return ErrLFSPointer
	})
	if err != nil {
		return nil, err
	}
	return manifest, nil
}

type lfsObject struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

type lfsAction struct {
	Href   string            `json:"href"`
	Header map[string]string `json:"header"`
}

const lfsContent = "application/vnd.git-lfs+json"

func (remote Repository) SupportsLFS() bool { _, err := remote.lfsBase(); return err == nil }

func (remote Repository) lfsBase() (string, error) {
	u, err := url.Parse(remote.URL)
	if remote.SSH != nil || err != nil || u.User != nil || u.Hostname() == "" ||
		!(u.Scheme == "https" || u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) ||
		strings.ContainsAny(remote.URL, "%?#\\") || u.Path == "/" || u.Path == "" || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return "", ErrLFSRoute
	}
	return strings.TrimSuffix(remote.URL, "/") + "/info/lfs/objects/", nil
}

var lfsClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Only the reviewed repository grants the basic transfer. Validate the
// entire response before contacting even the first download endpoint.
func (remote Repository) lfsBatch(ctx context.Context, manifest *gitcheckout.LFS) (map[string]lfsAction, error) {
	base, err := remote.lfsBase()
	if err != nil {
		return nil, err
	}
	if !manifest.Valid() {
		return nil, ErrLFSPointer
	}
	actions := map[string]lfsAction{}
	if len(manifest.Files) == 0 {
		return actions, nil
	}
	var objects []lfsObject
	expected := map[string]int64{}
	for _, f := range manifest.Files {
		if _, ok := expected[f.OID]; !ok {
			objects = append(objects, lfsObject{f.OID, f.Size})
		}
		expected[f.OID] = f.Size
	}
	body, _ := json.Marshal(map[string]any{"operation": "download", "transfers": []string{"basic"}, "objects": objects})
	req, err := http.NewRequestWithContext(ctx, "POST", base+"batch", bytes.NewReader(body))
	if err != nil {
		return nil, ErrLFSRoute
	}
	if remote.Password != "" {
		req.SetBasicAuth(remote.User, remote.Password)
	}
	req.Header.Set("Content-Type", lfsContent)
	req.Header.Set("Accept", lfsContent)
	resp, err := lfsClient.Do(req)
	if err != nil {
		return nil, ErrLFSObject
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return nil, ErrLFSRoute
	}
	if resp.StatusCode != 200 {
		return nil, ErrLFSObject
	}
	var batch struct {
		Transfer string
		Objects  []struct {
			OID     string
			Size    *int64
			Error   json.RawMessage
			Actions struct{ Download lfsAction }
		}
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if e != nil || len(data) > 1<<20 || json.Unmarshal(data, &batch) != nil || len(batch.Objects) != len(expected) ||
		batch.Transfer != "" && batch.Transfer != "basic" {
		return nil, ErrLFSObject
	}
	for _, o := range batch.Objects {
		want, ok := expected[o.OID]
		if !ok || o.Size == nil || *o.Size != want || len(o.Error) > 0 {
			return nil, ErrLFSObject
		}
		delete(expected, o.OID)
		a := o.Actions.Download
		if a.Href != base+o.OID || len(a.Header) > 1 {
			return nil, ErrLFSRoute
		}
		for key, v := range a.Header {
			if !strings.EqualFold(key, "Authorization") || len(v) > 8192 || strings.ContainsAny(v, "\x00\n\r") || v == "" {
				return nil, ErrLFSRoute
			}
		}
		actions[o.OID] = a
	}
	return actions, nil
}
func (remote Repository) CheckLFS(ctx context.Context, m *gitcheckout.LFS) error {
	_, err := remote.lfsBatch(ctx, m)
	return err
}

func (remote Repository) DownloadLFS(ctx context.Context, m *gitcheckout.LFS, guard func() error, w io.Writer) error {
	if err := guard(); err != nil {
		return err
	}
	actions, err := remote.lfsBatch(ctx, m)
	if err != nil {
		return err
	}
	for _, f := range m.Files {
		if err := guard(); err != nil {
			return err
		}
		a := actions[f.OID]
		req, e := http.NewRequestWithContext(ctx, "GET", a.Href, nil)
		if e != nil {
			return ErrLFSRoute
		}
		req.Header.Set("Accept-Encoding", "identity")
		if len(a.Header) == 0 && remote.Password != "" {
			req.SetBasicAuth(remote.User, remote.Password)
		}
		for _, auth := range a.Header {
			req.Header.Set("Authorization", auth)
		}
		resp, e := lfsClient.Do(req)
		if e != nil {
			return ErrLFSObject
		}
		if resp.StatusCode/100 == 3 {
			resp.Body.Close()
			return ErrLFSRoute
		}
		if resp.StatusCode != 200 || resp.ContentLength >= 0 && resp.ContentLength != f.Size {
			resp.Body.Close()
			return ErrLFSObject
		}
		if err := guard(); err != nil {
			resp.Body.Close()
			return err
		}
		sum := sha256.New()
		count, e := io.Copy(io.MultiWriter(w, sum), io.LimitReader(resp.Body, f.Size+1))
		resp.Body.Close()
		if e != nil || count != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.OID {
			return ErrLFSObject
		}
	}
	return guard()
}
