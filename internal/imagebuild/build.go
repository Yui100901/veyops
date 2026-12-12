// Package imagebuild streams a prepared tar to the explicitly selected Docker Engine.
package imagebuild

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

type endpoint struct {
	Socket string
	Target *struct {
		Host, Username, HostKeyFingerprint string
		Port                               int
	}
	Credential map[string]string
}
type input struct {
	Endpoint endpoint
	Options
}
type Registry struct{ Address, Username, Password string }
type Options struct {
	EngineID, Reference, Dockerfile string
	Registry                        *Registry
	BuildArgs                       map[string]string
}
type receipt struct {
	Log string `json:"log,omitempty"`
	ID  string `json:"id,omitempty"`
}

func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	// Only the header is buffered. SSH credentials and registry config never enter argv.
	var size uint32
	if e := binary.Read(in, binary.BigEndian, &size); e != nil || size == 0 || size > 2<<20 {
		return errors.New("invalid build metadata size")
	}
	header := make([]byte, size)
	if _, e := io.ReadFull(in, header); e != nil {
		return errors.New("incomplete build metadata")
	}
	var p input
	if e := json.Unmarshal(header, &p); e != nil || p.EngineID == "" || p.Reference == "" || p.Dockerfile == "" || path.IsAbs(p.Dockerfile) || path.Clean(p.Dockerfile) != p.Dockerfile || p.Dockerfile == ".." || strings.HasPrefix(p.Dockerfile, "../") {
		return errors.New("invalid build metadata")
	}
	var dial dockerendpoint.Dial
	if t := p.Endpoint.Target; t != nil {
		ssh, _, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Endpoint.Credential)
		if e != nil {
			return errors.New("SSH connection could not be verified")
		}
		defer ssh.Close()
		dial = ssh.DialContext
	}
	c, e := dockerendpoint.Open(p.Endpoint.Socket, dial)
	if e != nil {
		return errors.New("invalid Docker endpoint")
	}
	defer c.Close()
	return build(ctx, c, in, p.Options, out, nil)
}

// Build never forwards the daemon transcript to a persisted job. A Dockerfile
// may echo build arguments or other private context in the progress stream.
func Build(ctx context.Context, c *client.Client, in io.Reader, p Options) (string, error) {
	var id string
	err := build(ctx, c, in, p, io.Discard, &id)
	return id, err
}

func build(ctx context.Context, c *client.Client, in io.Reader, p Options, out io.Writer, result *string) error {
	info, e := c.Info(ctx, client.InfoOptions{})
	if e != nil || info.Info.ID != p.EngineID {
		return errors.New("Docker Engine identity changed before build")
	}
	opts := client.ImageBuildOptions{Dockerfile: p.Dockerfile, Tags: []string{p.Reference}, Version: "1", Remove: true, ForceRemove: true}
	if len(p.BuildArgs) > 0 {
		opts.BuildArgs = make(map[string]*string, len(p.BuildArgs))
		for k, v := range p.BuildArgs {
			opts.BuildArgs[k] = &v
		}
	}
	if r := p.Registry; r != nil {
		opts.AuthConfigs = map[string]registry.AuthConfig{r.Address: {Username: r.Username, Password: r.Password, ServerAddress: r.Address}}
	}
	res, e := c.ImageBuild(ctx, in, opts)
	if e != nil {
		return errors.New("Docker Engine rejected the build")
	}
	defer res.Body.Close()
	enc := json.NewEncoder(out)
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(make([]byte, 32768), 1<<20)
	id := ""
	for scan.Scan() {
		if strings.TrimSpace(scan.Text()) == "" {
			continue
		}
		var row struct {
			Stream, Error string
			ErrorDetail   *struct{ Message string }
			Aux           *struct{ ID string }
		}
		if e = json.Unmarshal(scan.Bytes(), &row); e != nil {
			return errors.New("invalid Docker build progress")
		}
		if row.Error != "" || row.ErrorDetail != nil {
			return errors.New("Dockerfile build failed")
		}
		if row.Stream != "" {
			if e = enc.Encode(receipt{Log: row.Stream}); e != nil {
				return e
			}
		}
		if row.Aux != nil && row.Aux.ID != "" {
			id = row.Aux.ID
		}
	}
	if scan.Err() != nil || !dockerinventory.ImageID.MatchString(id) {
		return errors.New("incomplete Docker build receipt")
	}
	image, e := c.ImageInspect(ctx, p.Reference)
	if e != nil || image.ID != id {
		return errors.New("built image does not match tag")
	}
	if result != nil {
		*result = id
		return nil
	}
	return enc.Encode(receipt{ID: id})
}
