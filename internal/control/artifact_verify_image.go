package control

import (
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

var artifactPlatform = regexp.MustCompile("^[a-z0-9_]+/[a-z0-9_]+(/[a-z0-9_.-]+)?$")
var artifactEngine = regexp.MustCompile("^[A-Za-z0-9:_-]{1,180}$")

func registeredArtifactImage(p object) bool {
	return p["kind"] == "DOCKER_IMAGE" && catalogDigest.MatchString(field(p, "imageId")) && catalogImage.MatchString(field(p, "imageReference")) && artifactPlatform.MatchString(field(p, "platform")) && artifactEngine.MatchString(field(p, "engineId"))
}

func (q *request) probeArtifactRegistry(registry object, id, ref, digest string) artifactCheck {
	if id == "" || !catalogDigest.MatchString(digest) || !catalogRegistryImage.MatchString(ref) {
		return artifactChanged
	}
	if registry == nil || registry["id"] != id {
		return artifactUnknown
	}
	address := field(registry, "registry_url")
	repo, prefix := strings.CutPrefix(ref, address+"/")
	repo, suffix := strings.CutSuffix(repo, "@"+digest)
	if !prefix || !suffix || !registryapi.ValidName(repo, false) {
		return artifactChanged
	}
	user, password, err := q.registryLogin(registry)
	if err != nil {
		return artifactUnknown
	}
	reg, err := registryapi.Distribution(address, user, password, repo, q.api.RegistryTransport)
	if err != nil {
		return artifactUnknown
	}
	got, err := registryapi.Digest(q.Context(), reg, repo, digest)
	switch {
	case errors.Is(err, registryapi.ErrManifestMissing):
		return artifactMissing
	case errors.Is(err, registryapi.ErrManifestChanged):
		return artifactChanged
	case err != nil:
		return artifactUnknown
	case got == digest:
		return artifactAvailable
	default:
		return artifactChanged
	}
}

// A manual inventory check looks up the registered immutable ID. A deployment
// has to be able to resolve the reference that will actually be used.
func (q *request) probeArtifactImage(t sshTarget, p object, byRef, cached bool) artifactCheck {
	if !registeredArtifactImage(p) {
		return artifactChanged
	}
	ref := field(p, "imageId")
	if byRef {
		ref = field(p, "imageReference")
	}
	result := artifactUnknown
	inspect := func(c *client.Client, engine string) error {
		if !cached && engine != p["engineId"] {
			result = artifactChanged
			return nil
		}
		im, err := c.ImageInspect(q.Context(), ref)
		missing := errdefs.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		info, err := c.Info(q.Context(), client.InfoOptions{})
		if err != nil {
			return err
		}
		platform := im.Os + "/" + im.Architecture
		if im.Variant != "" {
			platform += "/" + im.Variant
		}
		switch {
		case info.Info.ID != engine:
			result = artifactChanged
		case missing:
			result = artifactMissing
		case !catalogDigest.MatchString(im.ID) || !artifactPlatform.MatchString(platform):
			result = artifactUnknown
		case im.ID != p["imageId"] || platform != p["platform"]:
			result = artifactChanged
		default:
			result = artifactAvailable
		}
		return nil
	}
	if t.ID != "" {
		if err := q.runtimeDocker(t, "无法校验镜像", inspect); err != nil {
			return artifactUnknown
		}
		return result
	}
	if cached || field(p, "serverId") != "" {
		return artifactUnknown
	}
	socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	switch p["builderId"] {
	case "manager-webhook":
		socket = os.Getenv("WEBHOOK_BUILD_DOCKER_SOCKET")
	case "manager":
		if dc := os.Getenv("DOCKER_CONTEXT"); dc != "" && dc != "default" {
			return artifactUnknown
		}
	default:
		return artifactChanged
	}
	if socket == "" {
		return artifactUnknown
	}
	c, err := dockerendpoint.Open(socket, nil)
	if err != nil {
		return artifactUnknown
	}
	defer c.Close()
	info, err := c.Info(q.Context(), client.InfoOptions{})
	if err != nil || info.Info.ID == "" || inspect(c, info.Info.ID) != nil {
		return artifactUnknown
	}
	return result
}
