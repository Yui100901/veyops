package control

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

type fleetWork struct {
	item, name, kind, actor string
	host                    sshTarget
	job                     *taskworker.Job
	options                 fleetPreview
	plan                    struct {
		Endpoint     string
		RegistryPins [2]string
		Value        json.RawMessage
	}
}

func (v *fleetWork) load(q *request) error {
	var payload struct{ FleetItemID string }
	if json.Unmarshal(v.job.Raw, &payload) != nil || uuid.Validate(payload.FleetItemID) != nil {
		return imageConflict("任务缺少批次条目")
	}
	var options, plan string
	err := q.row("select i.id,i.name,i.item_kind,i.plan,b.options,t.created_by from docker_fleet_items i join docker_fleet_batches b on b.id=i.batch_id join tasks t on t.id=i.task_id where i.id=? and i.server_id=? and i.task_id=? and i.attempt=b.attempt and i.status='QUEUED' and t.task_type='DOCKER_FLEET'", payload.FleetItemID, v.host.ID, v.job.ID).Scan(&v.item, &v.name, &v.kind, &plan, &options, &v.actor)
	if err != nil {
		return err
	}
	if json.Unmarshal([]byte(plan), &v.plan) != nil || json.Unmarshal([]byte(options), &v.options) != nil || !slices.Contains(v.options.Servers, v.host.ID) || fleetEndpoint(v.host) != v.plan.Endpoint {
		return imageConflict("目标与预检不一致")
	}
	return v.validate(q)
}

func (v *fleetWork) validate(q *request) error {
	var role string
	err := q.row("select u.role from tasks t join users u on u.id=t.created_by join docker_fleet_items i on i.task_id=t.id where t.id=? and t.status='RUNNING' and t.attempt_count=? and t.lease_owner=? and t.lease_expires_at>? and t.deleted_at is null and u.id=? and u.status='ACTIVE' and u.must_change_password=0 and i.id=? and i.status in ('QUEUED','RUNNING')", v.job.ID, v.job.Attempt, v.job.Owner, now(), v.actor, v.item).Scan(&role)
	if err != nil || role != "ADMIN" && (role != "OPERATOR" || v.options.Kind == "CLEAN") {
		return imageConflict("任务租约或执行权限已变化")
	}
	fresh, err := q.sshTargets([]string{v.host.ID})
	if err != nil || fleetEndpoint(fresh[0]) != v.plan.Endpoint {
		return imageConflict("目标服务器或凭据已变化")
	}
	if v.options.Kind == "SYNC" {
		current, err := v.options.registries(q)
		if err != nil || current.pins() != v.plan.RegistryPins {
			return imageConflict("镜像仓库或凭据已变化")
		}
	}
	return nil
}

// DockerFleet is enabled on the standalone host only. A normal target and
// step own the intent; finishTarget writes their receipt and the item under
// one lease. A lost lease leaves an UNKNOWN item, never an automatic retry.
func (a *API) DockerFleet(dir string) func(context.Context, *taskworker.Job, taskworker.Binding, func(context.Context) error) taskworker.Result {
	return func(ctx context.Context, j *taskworker.Job, b taskworker.Binding, fence func(context.Context) error) taskworker.Result {
		v := fleetWork{host: snapshotTarget(b), job: j}
		q := a.recoveryRequest(ctx)
		var digest string
		err := v.load(q)
		if err == nil {
			err = q.withDockerSSH(ctx, v.host, func(ssh *transport.SSHClient) error {
				c, e := dockerendpoint.Open(v.host.Socket, ssh.DialContext)
				if e != nil {
					return e
				}
				defer c.Close()
				return withImageLock(ctx, ssh, func(active context.Context) error {
					var e error
					digest, e = v.execute(a.recoveryRequest(active), c, dir, fence)
					return e
				})
			})
		}
		r := imageResult(err, nil)
		receipt := &taskworker.FleetReceipt{Item: v.item, Status: "DONE", Digest: digest, Message: "已执行并核对结果"}
		if err != nil {
			receipt.Status = "FAILED"
			receipt.Message = r.Message
			if r.Status == "NEEDS_ATTENTION" {
				receipt.Status = "UNKNOWN"
			}
			if errors.Is(err, errFleetProtected) {
				receipt.Status = "SKIPPED"
				receipt.Message = "资源已变化或有新增引用，已跳过回收"
				code := 0
				r = taskworker.Result{Status: "SUCCESS", Exit: &code}
			}
		}
		if v.item != "" {
			r.Fleet = receipt
		}
		return r
	}
}

var errFleetProtected = errors.New("fleet protection changed")

func (v *fleetWork) execute(q *request, c *client.Client, dir string, fence func(context.Context) error) (string, error) {
	ctx := q.Context()
	var pin struct{ Engine string }
	if json.Unmarshal(v.plan.Value, &pin) != nil || pin.Engine == "" {
		return "", imageConflict("缺少引擎身份")
	}
	guard := func(ctx context.Context) error {
		if err := fence(ctx); err != nil {
			return err
		}
		if err := v.validate(q); err != nil {
			return err
		}
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil || info.Info.ID != pin.Engine {
			return imageConflict("目标引擎发生变化")
		}
		return nil
	}
	if err := guard(ctx); err != nil {
		return "", err
	}
	switch v.options.Kind {
	case "CLEAN":
		var p fleetAsset
		if json.Unmarshal(v.plan.Value, &p) != nil || p.Kind != v.kind || p.Name != v.name || p.Refs == nil || len(p.Refs) != 0 || (p.Kind != "volume" && p.Kind != "image") {
			return "", imageConflict("回收预检无效")
		}
		return "", v.reclaim(q, c, p, guard)
	case "EXPORT":
		var p imagearchive.ImageSet
		if v.kind != "set" || json.Unmarshal(v.plan.Value, &p) != nil {
			return "", imageConflict("镜像集快照无效")
		}
		digest, err := p.Export(ctx, c, dir, v.job.ID, v.job.LogKey, guard)
		if err != nil {
			return "", imageConflict(imagearchive.FailureMessage(err))
		}
		return digest, nil
	case "SYNC":
		var p fleetSync
		if v.kind != "sync" || json.Unmarshal(v.plan.Value, &p) != nil || !slices.Contains(v.options.Refs, v.name) {
			return "", imageConflict("同步快照无效")
		}
		r, err := v.options.registries(q)
		if err != nil || r.pins() != v.plan.RegistryPins {
			return "", imageConflict("仓库或凭据已变化")
		}
		current, _, err := v.options.previewSync(q, c, pin.Engine, v.host.ID, v.name, r)
		if err != nil {
			return "", err
		}
		if current.PreviousLocal != p.PreviousLocal && !p.matches(current.PreviousLocal) || current.PreviousRemote != p.PreviousRemote && p.Manifest != current.PreviousRemote {
			return "", imageConflict("目标标签已经变化，请重新预检")
		}
		current.PreviousLocal = p.PreviousLocal
		current.PreviousRemote = p.PreviousRemote
		if current != p {
			return "", imageConflict("预检后的来源、配置或架构发生变化")
		}
		return p.apply(q, c, r, v.host.ID, guard)
	}
	return "", imageConflict("未知批量操作")
}

func (v *fleetWork) reclaim(q *request, c *client.Client, p fleetAsset, guard func(context.Context) error) error {
	live, err := q.fleetInventory(q.Context(), c, p.Engine, v.host)
	if err != nil {
		return err
	}
	ok := slices.ContainsFunc(live, func(it fleetAsset) bool {
		return it.Kind == p.Kind && it.Name == p.Name && it.Identity == p.Identity && len(it.Refs) == 0
	})
	if !ok {
		return errFleetProtected
	}
	if err = guard(q.Context()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 10*time.Second)
	defer cancel()
	tx, err := q.api.Database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w := q.api.recoveryRequest(ctx)
	w.tx = tx
	// Keep this final section short. No inventory or registry reads while the
	// protection tables are held. The SDK uses neither force nor cascading prune.
	if q.api.Database.Dialect == "postgres" {
		_, err = w.exec("lock table artifacts, projects, docker_fleet_pins, docker_app_packages, docker_app_transfers, container_recreations in share mode")
	} else {
		_, err = w.exec("update servers set id=id where id=?", v.host.ID)
	}
	if err != nil {
		return err
	}
	refs, err := w.fleetReferences(p.Engine)
	if err != nil {
		return err
	}
	if len(refs[p.Kind+":"+p.Name]) != 0 {
		return errFleetProtected
	}
	identity := fleetResource{Engine: p.Engine, Name: p.Name, Kind: p.Kind, Identity: p.Identity}
	if inspectFleetResource(ctx, c, identity).Status != "PRESENT" {
		return errFleetProtected
	}
	if p.Kind == "image" {
		im, err := c.ImageInspect(ctx, p.Name)
		if err != nil || im.ID != p.Name {
			return errFleetProtected
		}
		if err = w.imageWritable(v.host.ID, "", im); err != nil {
			return err
		}
	}
	if err = v.validate(w); err != nil {
		return err
	}
	if p.Kind == "image" {
		_, err = c.ImageRemove(ctx, p.Name, client.ImageRemoveOptions{Force: false, PruneChildren: false})
	} else {
		_, err = c.VolumeRemove(ctx, p.Name, client.VolumeRemoveOptions{Force: false})
	}
	state := inspectFleetResource(ctx, c, identity)
	if state.Status == "ABSENT" && err == nil {
		return nil
	}
	if errdefs.IsConflict(err) && state.Status == "PRESENT" {
		return errFleetProtected
	}
	return uncertainImage("删除回执未能核实，请先复查原资源")
}
