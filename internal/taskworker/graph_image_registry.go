package taskworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

type GraphRegistry struct {
	RegistryID  string `json:"registryId"`
	RegistryURL string `json:"registryUrl"`
	Repository  string `json:"repository"`
	Revision    string `json:"revision"`
}

type graphPublishedImage struct {
	RegistryID  string `json:"registryId"`
	RegistryURL string `json:"registryUrl"`
	Reference   string `json:"reference"`
	Digest      string `json:"digest"`
}

func (p GraphRegistry) Valid() bool {
	host, err := registryapi.Address(p.RegistryURL)
	return err == nil && host == p.RegistryURL && (host == "localhost" || strings.ContainsAny(host, ".:")) &&
		validPathID(p.RegistryID) && graphChecksum.MatchString(p.Revision) && registryapi.ValidName(p.Repository, false) &&
		len(p.base()) <= 255
}

func (p GraphRegistry) base() string { return p.RegistryURL + "/" + p.Repository }

func (p GraphRegistry) tag(run, local string) string {
	key := sha256.Sum256([]byte(local))
	return fmt.Sprintf("%s:run-%s-%x", p.base(), run, key[:6])
}

func (h *Host) graphRegistryAuth(ctx context.Context, j *Job, t Target, p GraphRegistry) (string, error) {
	if h.GraphRegistry == nil || !p.Valid() {
		return "", errGraphPath
	}
	var auth string
	err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := j.graph.checkDocker(ctx, tx, j, t); err != nil {
			return err
		}
		var err error
		auth, err = h.GraphRegistry(ctx, tx, p, true)
		return err
	})
	return auth, err
}

// Push under the same per-host writer lock as the final local alias. Both
// the SDK progress receipt and a fresh distribution lookup must agree; an
// error frame never falls through to successful artifact registration.
func (h *Host) pushGraphImage(ctx context.Context, j *Job, t Target, c *client.Client, d GraphImage, r *GraphBuildReceipt) error {
	p := *d.Push
	local := d.Reference(j.graph.RunID)
	remote := p.tag(j.graph.RunID, local)
	if !p.Valid() {
		return errGraphPath
	}
	verify := func(ref string) error {
		if engine, err := graphEngineID(ctx, c); err != nil || engine != r.EngineID {
			return errGraphPath
		}
		id, platform, err := graphImageInfo(ctx, c, ref)
		if err != nil || id != r.ImageID || platform != r.Platform {
			return errGraphPath
		}
		return nil
	}
	if err := verify(local); err != nil {
		return err
	}
	id, _, err := graphImageInfo(ctx, c, remote)
	if errdefs.IsNotFound(err) {
		if _, err := h.graphRegistryAuth(ctx, j, t, p); err != nil {
			return err
		}
		if _, err := c.ImageTag(ctx, client.ImageTagOptions{Source: r.ImageID, Target: remote}); err != nil {
			return err
		}
	} else if err != nil || id != r.ImageID {
		return errGraphPath
	}
	if err := verify(remote); err != nil {
		return err
	}
	auth, err := h.graphRegistryAuth(ctx, j, t, p)
	if err != nil {
		return err
	}
	receipt, err := (images.Engine{Client: c}).Push(ctx, remote, auth, nil)
	digest := string(receipt.ManifestDigest)
	if err != nil || !dockerinventory.ImageID.MatchString(digest) {
		return errGraphPath
	}
	auth, err = h.graphRegistryAuth(ctx, j, t, p)
	if err != nil {
		return err
	}
	distribution, err := c.DistributionInspect(ctx, remote, client.DistributionInspectOptions{EncodedRegistryAuth: auth})
	if err != nil || string(distribution.Descriptor.Digest) != digest {
		return errGraphPath
	}
	if err := verify(remote); err != nil {
		return err
	}
	if err := verify(local); err != nil {
		return err
	}
	r.Published = &graphPublishedImage{RegistryID: p.RegistryID, RegistryURL: p.RegistryURL, Reference: p.base() + "@" + digest, Digest: digest}
	return nil
}

func (p *graphPublishedImage) Repository() string {
	if p == nil {
		return ""
	}
	repo, ok := strings.CutPrefix(p.Reference, p.RegistryURL+"/")
	if !ok {
		return ""
	}
	repo, ok = strings.CutSuffix(repo, "@"+p.Digest)
	if !ok {
		return ""
	}
	return repo
}

func (p *graphPublishedImage) Matches(pin GraphRegistry) bool {
	return p != nil && pin.Valid() && p.RegistryID == pin.RegistryID && p.RegistryURL == pin.RegistryURL &&
		p.Reference == pin.base()+"@"+p.Digest && dockerinventory.ImageID.MatchString(p.Digest)
}
