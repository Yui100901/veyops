package taskworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

type GraphImage struct {
	Push         *GraphRegistry `json:"push,omitempty"`
	ID           string         `json:"id"`
	DefinitionID string         `json:"artifactDefinitionId"`
	Name         string         `json:"name"`
	Revision     int64          `json:"revision"`
	Source       string         `json:"source"`
	BuildNodeID  string         `json:"buildNodeId,omitempty"`
}

type GraphBuild struct {
	NodeID      string `json:"nodeId"`
	ContextPath string `json:"contextPath"`
	Dockerfile  string `json:"dockerfile"`
}

type GraphBuildInputs struct {
	GraphBuild
	Digest    string   `json:"digest"`
	BuildArgs []string `json:"buildArgs"`
}

type GraphBuildReceipt struct {
	Published   *graphPublishedImage `json:"-"`
	ImageID     string               `json:"imageId"`
	EngineID    string               `json:"engineId"`
	Platform    string               `json:"platform"`
	BuildInputs GraphBuildInputs     `json:"buildInputs"`
}

var graphImageName = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
var graphImagePlatform = regexp.MustCompile(`^[a-z0-9_]+/[a-z0-9_]+(?:/[a-z0-9._-]+)?$`)

func (d GraphImage) Valid() bool {
	return (d.Push == nil || d.Push.Valid()) && validPathID(d.ID) && d.ID == d.DefinitionID && len(d.Name) <= 255 && graphImageName.MatchString(d.Name) &&
		(d.Source == "BUILT_IN" && d.BuildNodeID != "" || d.Source == "WORKSPACE" && d.BuildNodeID == "")
}

func (d GraphImage) Reference(run string) string { return d.Name + ":run-" + run }

func GraphImageSocket(socket string) bool {
	return path.IsAbs(socket) && path.Clean(socket) == socket && !strings.ContainsAny(socket, "?#") && !strings.ContainsFunc(socket, unicode.IsControl)
}

func (b GraphBuild) Valid() bool {
	if b.NodeID == "" || b.Dockerfile == "." {
		return false
	}
	for _, s := range []string{b.Dockerfile, b.ContextPath} {
		if !fs.ValidPath(s) || len(s) > 4096 || strings.Contains(s, "\\") || strings.ContainsFunc(s, unicode.IsControl) {
			return false
		}
		for _, part := range strings.Split(s, "/") {
			if part == ".git" || part == ".veyops" || strings.HasPrefix(part, ".veyops-owner-") {
				return false
			}
		}
	}
	return true
}

// Keep the original TS partition. A temporary tag is scoped to one node
// and one invocation, never to a shared user name or an untrusted ref.
func (b GraphBuild) reference(run string) string {
	d := sha256.Sum256([]byte(b.NodeID))
	d[6] = d[6]&0x0f | 0x80
	d[8] = d[8]&0x0f | 0xa0
	return "veyops-build/" + run + "/" + uuid.UUID(d[:16]).String() + ":" + strings.Repeat("0", 40) + "-" + run
}

func (r GraphBuildReceipt) Valid(b GraphBuild) bool {
	return b.Valid() && b == r.BuildInputs.GraphBuild && graphChecksum.MatchString(r.BuildInputs.Digest) && r.BuildInputs.BuildArgs != nil && len(r.BuildInputs.BuildArgs) == 0 &&
		dockerinventory.ImageID.MatchString(r.ImageID) && graphImagePlatform.MatchString(r.Platform) && graphEngine.MatchString(r.EngineID)
}

func (g *GraphCommand) checkDocker(ctx context.Context, tx *sql.Tx, j *Job, t Target) error {
	if !validPathID(g.RunID) || !GraphImageSocket(t.DockerSocketPath) {
		return errGraphPath
	}
	var project, kind, node string
	if err := tx.QueryRowContext(ctx, `select r.project_id,n.node_type,n.node_id from execution_flow_runs r join execution_node_runs n on n.run_id=r.id
	join servers s on s.id=r.execution_server_id join credentials c on c.id=s.credential_id
	where r.id=$1 and n.id=$2 and n.task_id=$3 and s.id=$4 and s.host=$5 and s.port=$6 and s.username=$7 and s.host_key_fingerprint=$8
	and s.is_active=1 and c.id=$9 and c.nonce=$10 and c.status='ACTIVE' and s.docker_socket_path=$11`,
		g.RunID, g.NodeRowID, j.ID, t.ID, t.Host, t.Port, t.Username, t.HostKeyFingerprint, t.CredentialID, t.CredentialNonce, t.DockerSocketPath).Scan(&project, &kind, &node); err != nil {
		return err
	}
	if g.Build != nil {
		if kind != "BUILD" || !g.Build.Valid() || node != g.Build.NodeID || len(g.Images) > 0 {
			return errGraphPath
		}
		return nil
	}
	if kind == "SHELL" || kind == "CHECK" || kind == "BUILD" {
		for _, input := range g.Inputs {
			if input.Kind == "DOCKER_IMAGE" && input.Source != "CURRENT" && input.Valid(t) {
				return nil
			}
		}
		return errGraphPath
	}
	if kind != "END" || len(g.Images) == 0 || len(g.Images) > 20 {
		return errGraphPath
	}
	for _, d := range g.Images {
		if !d.Valid() {
			return errGraphPath
		}
		var current bool
		if err := tx.QueryRowContext(ctx, `select exists(select 1 from project_artifact_definitions where project_id=$1 and id=$2 and slug=$3 and kind='DOCKER_IMAGE' and updated_at=$4)`,
			project, d.ID, d.Name, d.Revision).Scan(&current); err != nil || !current {
			return errGraphPath
		}
	}
	return nil
}

// The SDK uses a forwarded Unix socket. Re-read the full endpoint, lease
// and binding after authentication and immediately before each mutation.
func (h *Host) withGraphDocker(ctx context.Context, j *Job, t Target, fn func(context.Context, *client.Client, func() error) error) error {
	guard := func(ctx context.Context) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return j.graph.checkDocker(ctx, tx, j, t) })
	}
	if err := guard(ctx); err != nil {
		return err
	}
	credential, err := h.queue.credential(ctx, t, h.vault)
	if err != nil {
		return err
	}
	ssh, _, err := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, credential)
	if err != nil {
		return err
	}
	defer ssh.Close()
	c, err := dockerendpoint.OpenTimeout(t.DockerSocketPath, ssh.DialContext, 21*time.Minute)
	if err != nil {
		return err
	}
	defer c.Close()
	return transport.WithImageLock(ctx, ssh, func(locked context.Context) error {
		if err := guard(locked); err != nil {
			return err
		}
		return fn(locked, c, func() error { return guard(locked) })
	})
}

func graphEngineID(ctx context.Context, c *client.Client) (string, error) {
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || !graphEngine.MatchString(info.Info.ID) {
		return "", errGraphPath
	}
	return info.Info.ID, nil
}

func graphImageInfo(ctx context.Context, c *client.Client, ref string) (string, string, error) {
	im, err := c.ImageInspect(ctx, ref)
	if err != nil {
		return "", "", err
	}
	platform := strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/")
	if !dockerinventory.ImageID.MatchString(im.ID) || !graphImagePlatform.MatchString(platform) {
		return "", "", errGraphPath
	}
	return im.ID, platform, nil
}

func readGraphBuild(ctx context.Context, tx *sql.Tx, run, node string) (GraphBuildReceipt, error) {
	var r GraphBuildReceipt
	var raw string
	err := tx.QueryRowContext(ctx, `select output_json from execution_node_runs where run_id=$1 and node_id=$2 and node_type='BUILD' and status='SUCCESS'`, run, node).Scan(&raw)
	if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.BuildInputs.NodeID != node || !r.Valid(r.BuildInputs.GraphBuild) {
		return r, errGraphPath
	}
	return r, nil
}
