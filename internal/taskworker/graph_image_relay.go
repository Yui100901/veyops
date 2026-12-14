package taskworker

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// The destination lock is held by withGraphDocker. Read the producer by
// immutable ID over a second pinned SSH channel, without acquiring another
// writer lock. Refuse archives that would also import unrelated aliases.
func (h *Host) graphImageArchive(ctx context.Context, target Target, p graphImageSource, archive *os.File, check func(context.Context) error) error {
	reader := p.source
	address := func(t Target) string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }
	if address(reader) != address(target) {
		release, ok := h.Connections.TryAcquire(address(reader), true)
		if !ok {
			return errGraphPath
		}
		defer release()
	}
	if err := check(ctx); err != nil {
		return err
	}
	cred, err := h.queue.credential(ctx, reader, h.vault)
	if err != nil {
		return err
	}
	conn, _, err := transport.Dial(ctx, transport.Endpoint{Address: address(reader), User: reader.Username, Fingerprint: reader.HostKeyFingerprint}, cred)
	if err != nil {
		return err
	}
	defer conn.Close()
	src, err := dockerendpoint.OpenTimeout(reader.DockerSocketPath, conn.DialContext, 21*time.Minute)
	if err != nil {
		return err
	}
	defer src.Close()
	verify := func() error {
		if err := check(ctx); err != nil {
			return err
		}
		if engine, err := graphEngineID(ctx, src); err != nil || engine != p.EngineID {
			return errGraphPath
		}
		id, platform, err := graphImageInfo(ctx, src, p.ImageReference)
		if err != nil || id != p.ImageID || p.Platform != platform {
			return errGraphPath
		}
		return nil
	}
	if err = verify(); err != nil {
		return err
	}
	osName, rest, _ := strings.Cut(p.Platform, "/")
	arch, variant, _ := strings.Cut(rest, "/")
	stream, err := (images.Engine{Client: src}).OpenSave(ctx, []string{p.ImageID}, oci.Platform{OS: osName, Architecture: arch, Variant: variant})
	if err != nil {
		return err
	}
	n, err := io.Copy(archive, io.LimitReader(stream, imagearchive.MaxUpload+1))
	if err = errors.Join(err, stream.Close()); err != nil || n > imagearchive.MaxUpload {
		return errGraphPath
	}
	if err = verify(); err != nil {
		return err
	}
	entries, err := imagearchive.InspectSave(ctx, archive, n)
	if err != nil || len(entries) != 1 || entries[0].ImageID != p.ImageID || entries[0].Platform != p.Platform || len(entries[0].Tags) != 0 {
		return errGraphPath
	}
	_, err = archive.Seek(0, io.SeekStart)
	return err
}

func (h *Host) relayGraphImage(ctx context.Context, j *Job, t Target, dest *client.Client, p graphImageSource, check func(context.Context) error, mutated *bool) error {
	// A cache miss is the only case that authorizes a load. Never overwrite
	// a name after a failed inspect or a conflicting cache hit.
	name, run, ok := strings.Cut(p.ImageReference, ":run-")
	if !ok || !registryapi.ValidImageRepository(name) || !validPathID(run) {
		return errGraphPath
	}
	id, platform, err := graphImageInfo(ctx, dest, p.ImageID)
	if errdefs.IsNotFound(err) && p.pull != nil {
		if err := check(ctx); err != nil {
			return err
		}
		auth, e := h.graphRegistryAuth(ctx, j, t, *p.pull)
		if e != nil || !p.Published.Matches(*p.pull) {
			return errGraphPath
		}
		osName, rest, _ := strings.Cut(p.Platform, "/")
		arch, variant, _ := strings.Cut(rest, "/")
		// SDK Engine.Pull follows the pull with platform-specific inspect,
		// which requires API 1.49. Older engines accept a platform on pull.
		// Verify their regular inspect response instead, and never replay a
		// completed or ambiguous download as a second archive load.
		stream, pullErr := dest.ImagePull(ctx, p.Published.Reference, client.ImagePullOptions{
			RegistryAuth: auth, Platforms: []oci.Platform{{OS: osName, Architecture: arch, Variant: variant}},
		})
		if pullErr == nil {
			*mutated = true
			_, readErr := images.ConsumeProgress(ctx, "pull", nil, stream)
			if err := errors.Join(readErr, stream.Close()); err != nil {
				return err
			}
			id, platform, err = graphImageInfo(ctx, dest, p.Published.Reference)
			if err != nil || id != p.ImageID || platform != p.Platform {
				return errGraphPath
			}
		} else if !errdefs.IsNotFound(pullErr) && !errdefs.IsPermissionDenied(pullErr) && !errdefs.IsUnauthorized(pullErr) {
			*mutated = true
			return pullErr
		}
	}
	if errdefs.IsNotFound(err) {
		if t.ID == p.ServerID {
			return errGraphPath
		}
		f, err := os.CreateTemp("", "veyops-graph-image-*.tar")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		defer f.Close()
		if err := h.graphImageArchive(ctx, t, p, f, check); err != nil {
			return err
		}
		if err := check(ctx); err != nil {
			return err
		}
		*mutated = true
		if _, err := (images.Engine{Client: dest}).Load(ctx, f, nil); err != nil {
			return err
		}
		id, platform, err = graphImageInfo(ctx, dest, p.ImageID)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if id != p.ImageID || platform != p.Platform {
		return errGraphPath
	}
	if err := check(ctx); err != nil {
		return err
	}
	current, platform, err := graphImageInfo(ctx, dest, p.ImageReference)
	if err == nil && current == p.ImageID && platform == p.Platform {
		return nil
	}
	if !errdefs.IsNotFound(err) {
		return errGraphPath
	}
	*mutated = true
	_, err = dest.ImageTag(ctx, client.ImageTagOptions{Source: p.ImageID, Target: p.ImageReference})
	return err
}
