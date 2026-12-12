package control

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

func artifactLocationKey(p object) string {
	var identity any = field(p, "path")
	if p["location"] == "DOCKER_ENGINE" {
		identity = []any{p["engineId"], p["imageId"]}
	}
	host := field(p, "serverId")
	if host == "" {
		host = field(p, "builderId")
	}
	return selectionHash([]any{p["location"], []any{host, identity}})
}
func sameCleanupObject(a, b object) bool {
	for _, key := range []string{"owner", "kind", "location", "serverId", "hostKeyFingerprint", "builderId", "sha256", "sizeBytes", "ownerToken", "path", "engineId", "imageId", "imageReference", "platform", "workspace"} {
		if selectionHash(a[key]) != selectionHash(b[key]) {
			return false
		}
	}
	return true
}

func (q *request) removeManagedArtifact(row, p object, fence func() error) cleanupOutcome {
	if p["owner"] != "MANAGED" || p["kind"] != row["artifact_kind"] || field(row, "server_id") != field(p, "serverId") {
		return cleanupKeep("实物与登记类型不一致")
	}
	ev := artifactEvidence{Row: row, Physical: p}
	if id := field(p, "serverId"); id != "" {
		hosts, err := q.sshTargets([]string{id})
		if err != nil || hosts[0].Fingerprint != field(p, "hostKeyFingerprint") {
			return cleanupDefer("服务器或 SSH 指纹发生变化")
		}
		ev.Host = hosts[0]
	}
	switch p["location"] {
	case "DOCKER_ENGINE":
		return q.removeArtifactImage(ev, fence)
	case "BUILDER_PATH":
		if p["workspace"] != nil && row["storage_type"] == "LOCAL_FILE" && isManagedRetentionArchive(row) {
			// A retained manager workspace is represented by its archive. A registration
			// is not authority to delete a free-form path on the management machine.
			return cleanupDone()
		}
		if !slices.Contains([]string{"FILE", "DIRECTORY"}, field(p, "kind")) || ev.Host.ID != "" || q.api.Vault == nil {
			return cleanupKeep("本地实物归属无法验证")
		}
		return q.removeLocalSlot(ev, fence)
	case "SERVER_PATH":
		if ev.Host.ID == "" || q.api.Vault == nil || !slices.Contains([]string{"FILE", "DIRECTORY"}, field(p, "kind")) {
			return cleanupKeep("服务器实物归属无法验证")
		}
		return q.removeRemoteSlot(ev, fence)
	}
	return cleanupKeep("此类实物需要由原提供方处理")
}

func (q *request) removeLocalSlot(ev artifactEvidence, fence func() error) cleanupOutcome {
	retry := cleanupDefer("本地目录内容或所有者已变化")
	p := ev.Physical
	id := filepath.Base(filepath.Dir(field(p, "path")))
	if !catalogRunID.MatchString(id) || field(p, "ownerToken") != q.api.Vault.ArtifactOwner("manager", id) {
		return retry
	}
	root, err := archivefile.Directory(taskLogDir(), "artifact-objects")
	if errors.Is(err, os.ErrNotExist) {
		return cleanupDone()
	}
	if err != nil {
		return retry
	}
	defer root.Close()
	info, err := root.Lstat(id)
	if errors.Is(err, os.ErrNotExist) {
		return cleanupDone()
	}
	if err != nil || !info.IsDir() {
		return retry
	}
	before, err := root.Lstat(filepath.Join(id, "payload"))
	if err != nil {
		return retry
	}
	if q.probeArtifact(ev, nil, false) != artifactAvailable || fence() != nil {
		return retry
	}
	current, err := root.Lstat(id)
	if err != nil || !os.SameFile(info, current) {
		return retry
	}
	after, err := root.Lstat(filepath.Join(id, "payload"))
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return retry
	}
	// Do not delete any extra contents in a directory claimed to be a slot.
	slot, err := root.OpenRoot(id)
	if err != nil {
		return retry
	}
	defer slot.Close()
	listing, err := slot.Open(".")
	if err != nil {
		return retry
	}
	entries, err := listing.ReadDir(-1)
	listing.Close()
	if err != nil || len(entries) != 3 || slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return !slices.Contains([]string{"payload", ".digest", ".owner"}, e.Name()) || e.Type()&os.ModeSymlink != 0
	}) {
		return retry
	}
	for _, name := range []string{"payload", ".digest", ".owner"} {
		if err = slot.RemoveAll(name); err != nil {
			return retry
		}
	}
	slot.Close()
	if err = root.Remove(id); err != nil {
		return retry
	}
	return cleanupDone()
}

// The verification script reconstructs the signed slot from HOME. It holds
// the workspace lock until this process accepts the exact digest and size.
const removeVerifiedSlot = `
printf '\n'
IFS= read -r approval
[[ "$approval" == remove ]] || exit 45
if [[ "$mode" == workspace ]]; then
 [[ ! -L "$control/owner" && ! -L "$control/identity" && "$control" == "$(realpath -e -- "$control")" && "$workspace" == "$(realpath -e -- "$workspace")" && "$(cat -- "$control/owner")" == "$owner" && "$(cat -- "$control/identity")" == "$(stat -c '%d:%i' -- "$workspace")" ]] || exit 45
 [[ "$(workspace_digest)" == "$receipt" ]] || exit 45
 rm -rf --one-file-system -- "$workspace" "$control"
else
 [[ ! -L "$slot/.owner" && "$slot" == "$(realpath -e -- "$slot")" && "$(cat -- "$slot/.owner")" == "$owner" && ! -L "$slot/payload" ]] || exit 45
 shopt -s nullglob dotglob
 for entry in "$slot"/*; do
  case "$entry" in
   "$slot/payload"|"$slot/.owner") ;;
   "$slot/.digest") [[ -f "$entry" && ! -L "$entry" && "$(cat -- "$entry")" == "$receipt" ]] || exit 45 ;;
   *) exit 45 ;;
  esac
 done
 [[ "$(artifact_digest "$kind" "$slot/payload" "$links")" == "$receipt" ]] || exit 45
 rm -rf --one-file-system -- "$slot/payload"
 rm -f -- "$slot/.owner" "$slot/.digest"
 rmdir -- "$slot"
fi
`

func (q *request) removeRemoteSlot(ev artifactEvidence, fence func() error) cleanupOutcome {
	p, t := ev.Physical, ev.Host
	script, err := q.artifactScript(ev)
	n, ok := p["sizeBytes"].(float64)
	retry := cleanupDefer("服务器文件、所有者或连接无法核实")
	if err != nil || !ok || n < 0 || n > 1<<53-1 || float64(int64(n)) != n || !targetDigest.MatchString(field(p, "sha256")) {
		return retry
	}
	receipt := field(p, "sha256") + ":" + strconv.FormatInt(int64(n), 10) + "\n"
	ctx := q.Context()
	release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return retry
	}
	defer release()
	err = q.withDockerSSH(ctx, t, func(conn *transport.SSHClient) error {
		s, err := conn.NewSession()
		if err != nil {
			return err
		}
		defer s.Close()
		in, err := s.StdinPipe()
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := s.StdoutPipe()
		if err != nil {
			return err
		}
		script = strings.Replace(script, "flock -s 9", "flock -x 9", 1)
		// Read one complete compound command before running it. The ownership
		// token is written to stdin, never to the command line.
		if err = s.Start("bash -s"); err != nil {
			return err
		}
		if _, err = io.WriteString(in, "{\nreceipt="+shellArgument(strings.TrimSpace(receipt))+"\n"+script+removeVerifiedSlot+"\n}\n"); err != nil {
			return err
		}
		got, err := bufio.NewReader(io.LimitReader(out, 128)).ReadString('\n')
		if err != nil {
			in.Close()
			var exit interface{ ExitStatus() int }
			if wait := s.Wait(); got == "" && errors.As(wait, &exit) && exit.ExitStatus() == 44 {
				return nil
			}
			return errCleanupClaim
		}
		if got != receipt || fence() != nil {
			return errCleanupClaim
		}
		if _, err = io.WriteString(in, "remove\n"); err != nil {
			return err
		}
		in.Close()
		return s.Wait()
	})
	if err != nil {
		return retry
	}
	return cleanupDone()
}

var cleanupImageTag = regexp.MustCompile(`^veyops-build/[a-f0-9-]{36}(/[a-f0-9-]{36})?:[a-f0-9]{40,64}-[a-f0-9-]{36}$`)

// A second server registration may refer to the same engine, with another
// physical key. Registrations without a key can still name this exact tag.
func (q *request) otherArtifactImage(p object) (bool, error) {
	rows, err := q.rows("select server_id,physical_json,storage_key,image_digest,archive_image_id from artifacts where artifact_type='DOCKER_IMAGE' and lifecycle_state<>'DELETED' and (physical_key is null or physical_key<>?) and (physical_json is not null or storage_type='REMOTE_IMAGE')", artifactLocationKey(p))
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if field(r, "server_id") == field(p, "serverId") && (r["storage_key"] == p["imageReference"] || r["image_digest"] == p["imageId"] || r["archive_image_id"] == p["imageId"]) {
			return true, nil
		}
		if r["physical_json"] == nil {
			continue
		}
		peer, err := parseObject(r["physical_json"])
		if err != nil {
			return false, err
		}
		if peer["engineId"] == p["engineId"] && peer["imageId"] == p["imageId"] {
			return true, nil
		}
	}
	return false, nil
}
func (q *request) removeArtifactImage(ev artifactEvidence, fence func() error) cleanupOutcome {
	p, t := ev.Physical, ev.Host
	id, ref, engine := field(p, "imageId"), field(p, "imageReference"), field(p, "engineId")
	if !registeredArtifactImage(p) || !cleanupImageTag.MatchString(ref) {
		return cleanupKeep("镜像不属于平台构建标签")
	}
	ctx := q.Context()
	result := cleanupDefer("镜像或引擎无法核实")
	remove := func(ctx context.Context, c *client.Client) error {
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil || info.Info.ID != engine {
			return errCleanupClaim
		}
		im, err := inspectOptional(ctx, c, id)
		if err != nil {
			return err
		}
		if im.ID == "" {
			result = cleanupDone()
			return nil
		}
		platform := strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/")
		if im.ID != id || platform != p["platform"] {
			return errCleanupClaim
		}
		if len(im.RepoTags) != 1 || im.RepoTags[0] != ref || len(im.RepoDigests) > 0 {
			result = cleanupKeep("镜像包含共享标签或仓库引用")
			return nil
		}
		users, err := c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("ancestor", id)})
		if err != nil {
			return err
		}
		other, err := q.otherArtifactImage(p)
		if err != nil {
			return err
		}
		if other || len(users.Items) > 0 || q.platformImageRefs(engine, id) != nil {
			result = cleanupKeep("镜像仍受容器、应用包、恢复点或人工保护")
			return nil
		}
		if err = fence(); err != nil {
			return err
		}
		if _, err = c.ImageRemove(ctx, id, client.ImageRemoveOptions{Force: false, PruneChildren: false}); err != nil {
			return err
		}
		if im, err = inspectOptional(ctx, c, id); err != nil || im.ID != "" {
			return errCleanupClaim
		}
		result = cleanupDone()
		return nil
	}
	if t.ID == "" {
		socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
		if socket == "" {
			socket = "/var/run/docker.sock"
		}
		switch p["builderId"] {
		case "manager-webhook":
			socket = os.Getenv("WEBHOOK_BUILD_DOCKER_SOCKET")
		case "manager":
			if s := os.Getenv("DOCKER_CONTEXT"); s != "" && s != "default" {
				return result
			}
		default:
			return result
		}
		if !strings.HasPrefix(socket, "/") {
			return result
		}
		c, err := dockerendpoint.Open(socket, nil)
		if err != nil {
			return result
		}
		defer c.Close()
		if err = remove(ctx, c); err != nil {
			return cleanupDefer("镜像清理未确认")
		}
	} else {
		release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), true)
		if err != nil {
			return result
		}
		defer release()
		err = q.withDockerSSH(ctx, t, func(conn *transport.SSHClient) error {
			c, err := dockerendpoint.Open(t.Socket, conn.DialContext)
			if err != nil {
				return err
			}
			defer c.Close()
			return withImageLock(ctx, conn, func(ctx context.Context) error { return remove(ctx, c) })
		})
		if err != nil {
			return cleanupDefer("服务器镜像清理未确认")
		}
	}
	return result
}
