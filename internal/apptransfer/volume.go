// Package apptransfer copies a verified volume through a stopped, task-owned Docker helper.
package apptransfer

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

var errWriteUnknown = errors.New("volume write requires reconciliation")

const ownerLabel = "io.veyops.app-transfer"
const maxVolume = 1 << 30

var identifier = regexp.MustCompile("^[0-9a-f]{64}$")
var archiveName = regexp.MustCompile("^volume-[0-9]+[.]tar$")

type request struct {
	Operation, EngineID, Helper, Path, Owner, Volume, File, SHA256 string
	Limit                                                          int64
	Endpoint                                                       struct {
		Socket string
		Target *struct {
			Host, Username, HostKeyFingerprint string
			Port                               int
		}
		Credential map[string]string
	}
}
type receipt struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func (p request) valid() bool {
	owner, e := uuid.Parse(p.Owner)
	mount, err := uuid.Parse(strings.TrimPrefix(p.Path, "/veyops-"))
	return e == nil && err == nil && p.Owner == owner.String() && p.Path == "/veyops-"+mount.String() &&
		identifier.MatchString(p.Helper) && p.Volume != "" && p.EngineID != "" &&
		filepath.IsAbs(p.File) && archiveName.MatchString(filepath.Base(p.File)) &&
		p.Limit > 0 && p.Limit <= maxVolume && (p.Operation == "capture" || (p.Operation == "restore" && identifier.MatchString(p.SHA256)))
}

func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	var p request
	data, err := io.ReadAll(io.LimitReader(in, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, &p) != nil || !p.valid() {
		return errors.New("invalid volume transfer request")
	}
	var dial dockerendpoint.Dial
	if t := p.Endpoint.Target; t != nil {
		conn, _, err := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Endpoint.Credential)
		if err != nil {
			return errors.New("volume SSH identity check failed")
		}
		defer conn.Close()
		dial = conn.DialContext
	}
	c, err := dockerendpoint.OpenTimeout(p.Endpoint.Socket, dial, 30*time.Minute)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = verifyHelper(ctx, c, p); err != nil {
		return err
	}
	var r receipt
	if p.Operation == "capture" {
		r, err = capture(ctx, c, p)
	} else {
		r, err = restore(ctx, c, p, nil)
	}
	if errors.Is(err, errWriteUnknown) {
		return json.NewEncoder(out).Encode(map[string]bool{"unknown": true})
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}

func verifyHelper(ctx context.Context, c *client.Client, p request) error {
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.ID != p.EngineID {
		return errors.New("volume Engine identity changed")
	}
	h, err := c.ContainerInspect(ctx, p.Helper, client.ContainerInspectOptions{})
	if err != nil {
		return errors.New("volume helper unavailable")
	}
	v := h.Container
	if v.ID != p.Helper || v.Config == nil || v.Config.Labels[ownerLabel] != "helper-"+p.Owner || v.State == nil || v.State.Status != "created" || v.State.Running || v.HostConfig == nil || !v.HostConfig.ReadonlyRootfs {
		return errors.New("invalid volume helper identity")
	}
	mounted := false
	for _, m := range v.Mounts {
		if m.Destination == p.Path && m.Type == "volume" && m.Name == p.Volume && m.RW == (p.Operation == "restore") {
			mounted = true
		}
	}
	if !mounted {
		return errors.New("volume helper mount changed")
	}
	return nil
}

func capture(ctx context.Context, c *client.Client, p request) (r receipt, err error) {
	res, err := c.CopyFromContainer(ctx, p.Helper, client.CopyFromContainerOptions{SourcePath: p.Path + "/."})
	if err != nil {
		return r, errors.New("source volume read failed")
	}
	defer res.Content.Close()
	f, err := os.OpenFile(p.File, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return r, err
	}
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(p.File)
		}
	}()
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(res.Content, p.Limit+1))
	if err != nil || n > p.Limit {
		return r, errors.New("source archive incomplete or over budget")
	}
	return receipt{n, hex.EncodeToString(digest.Sum(nil))}, nil
}

// Docker returns the root directory itself even for an empty volume.
func emptyArchive(r io.Reader) bool {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(data) > limit || len(data) < 1024 || len(data)%512 != 0 || !allZeros(data[len(data)-1024:]) {
		return false
	}
	input := bytes.NewReader(data)
	archive := tar.NewReader(input)
	root := false
	for {
		h, err := archive.Next()
		if err == io.EOF {
			return allZeros(data[len(data)-input.Len():])
		}
		if err != nil || root || h.Typeflag != tar.TypeDir || (h.Name != "." && h.Name != "./") || h.Size != 0 {
			return false
		}
		root = true
	}
}

func allZeros(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

// RestorePinned uploads to an already inspected, stopped helper. Its caller
// owns the helper and must compare the complete tree after a lost reply.
func RestorePinned(ctx context.Context, c *client.Client, engine, owner, volume, helper, path, file, digest string, size int64, guard func() error) (unknown bool, err error) {
	p := request{Operation: "restore", EngineID: engine, Owner: owner, Volume: volume, Helper: helper, Path: path, File: file, SHA256: digest, Limit: size}
	if !p.valid() || guard == nil {
		return false, errors.New("invalid pinned volume request")
	}
	_, err = restore(ctx, c, p, func() error {
		if e := verifyHelper(ctx, c, p); e != nil {
			return e
		}
		return guard()
	})
	return errors.Is(err, errWriteUnknown), err
}

func restore(ctx context.Context, c *client.Client, p request, guard func() error) (receipt, error) {
	var r receipt
	st, err := os.Lstat(p.File)
	if err != nil || !st.Mode().IsRegular() || st.Size() != p.Limit {
		return r, errors.New("invalid staged archive")
	}
	f, err := os.Open(p.File)
	if err != nil {
		return r, err
	}
	defer f.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(f, p.Limit+1))
	if err != nil || n != p.Limit || hex.EncodeToString(digest.Sum(nil)) != p.SHA256 {
		return r, errors.New("staged archive digest changed")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return r, err
	}
	volume, err := c.VolumeInspect(ctx, p.Volume, client.VolumeInspectOptions{})
	if err != nil || volume.Volume.Name != p.Volume || volume.Volume.Driver != "local" || len(volume.Volume.Options) != 0 || volume.Volume.Labels[ownerLabel] != p.Owner {
		return r, errors.New("target volume ownership changed")
	}
	rows, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return r, err
	}
	for _, v := range rows.Items {
		if v.ID != p.Helper {
			for _, m := range v.Mounts {
				if m.Name == p.Volume {
					return r, errors.New("target volume in use")
				}
			}
		}
	}
	before, err := c.CopyFromContainer(ctx, p.Helper, client.CopyFromContainerOptions{SourcePath: p.Path + "/."})
	if err != nil {
		return r, errors.New("target volume cannot be checked")
	}
	empty := emptyArchive(before.Content)
	before.Content.Close()
	if !empty {
		return r, errors.New("target volume contains data")
	}
	if guard != nil {
		if err := guard(); err != nil {
			return r, err
		}
	}
	_, err = c.CopyToContainer(ctx, p.Helper, client.CopyToContainerOptions{DestinationPath: p.Path, Content: f})
	if err != nil {
		return r, errWriteUnknown
	}
	return receipt{n, p.SHA256}, nil
}
