package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/dockerrecreation"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Save only the opaque binding and location alongside the sanitized preview.
// The actual Docker labels stay in memory during Prepare.
type recreationPlan struct {
	dockerrecreation.Preview
	LocationID string `json:"locationId,omitempty"`
	Binding    string `json:"binding,omitempty"`
}

func (q *request) checkRecreationBinding(t sshTarget, p recreationPlan, actor string) error {
	if p.Binding == "" && p.LocationID == "" {
		return nil
	}
	rows, err := q.rows(`select l.id as "locationId",m.revision as "monitorRevision",m.id as "monitorId",
		s.id as "serviceId",p.id as "projectId"
		from service_log_sources l join service_monitors m on m.id=l.monitor_id
		left join services s on s.id=m.service_id left join projects p on p.id=m.project_id
		where l.id=? and l.server_id=? and l.type='DOCKER' and l.removed_at is null
		and s.archived_at is null and p.deleted_at is null
		and exists(select 1 from users where id=? and status='ACTIVE' and role in ('ADMIN','OPERATOR'))`, p.LocationID, t.ID, actor)
	if err != nil {
		return err
	}
	item := dockerinventory.Instance{ID: p.OriginalID, Name: p.Name, Type: "DOCKER", Associations: rows}
	if p.Binding == "" || p.OriginalImage != p.TargetImage {
		return reject(409, "请按原配置重新预览")
	}
	return requireRuntimeBinding(t, item, p.Binding)
}

func (a *API) recreationRoutes(r chi.Router) {
	const path = "servers/{id}/container-recreations"
	a.direct(r, "POST", path+"/preview", 201, operator, (*request).previewContainer)
	a.route(r, "POST", path+"/{receipt}/execute", 201, operator, (*request).confirmContainer)
}
func (q *request) recreationEngine(ctx context.Context, t sshTarget, f func(*dockerrecreation.Moby) error) error {
	return q.withDockerSocket(ctx, t, func(dial dockerendpoint.Dial) error {
		c, e := dockerendpoint.Open(t.Socket, dial)
		if e != nil {
			return e
		}
		defer c.Close()
		return f(dockerrecreation.New(c))
	})
}
func (q *request) previewContainer() (any, error) {
	b, e := q.body("containerId", "image", "binding")
	if e != nil {
		return nil, e
	}
	binding, e := optionalRuntimeBinding(b)
	if e != nil {
		return nil, e
	}
	id, ref := field(b, "containerId"), field(b, "image")
	if binding != "" && ref != "" {
		return nil, reject(400, "已绑定服务仅支持按原镜像重建")
	}
	if !dockerinventory.ContainerID.MatchString(id) || (b["image"] != nil && (len(ref) > 512 || !dockerrecreation.Immutable.MatchString(ref))) {
		return nil, reject(400, "需要完整的容器 ID 和不可变镜像引用")
	}
	t, e := q.dockerTarget()
	if e != nil {
		return nil, e
	}
	endpoint := dockerEndpoint(t)
	ctx, stop := context.WithTimeout(q.Context(), 30*time.Second)
	defer stop()
	var p recreationPlan
	var fingerprint string
	e = q.recreationEngine(ctx, t, func(d *dockerrecreation.Moby) error {
		var e error
		p.Preview, fingerprint, e = d.Prepare(ctx, id, ref, endpoint)
		return e
	})
	if e != nil {
		var c *dockerrecreation.Conflict
		if errors.As(e, &c) {
			return nil, reject(409, c.Error())
		}
		return nil, reject(409, "无法核验原容器、镜像、卷或外部网络")
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.verifyDocker(t); e != nil {
			return nil, e
		}
		if binding != "" {
			items := []dockerinventory.Instance{{ID: id, Name: p.Name, Type: "DOCKER", Runtime: p.Runtime}}
			if e := q.linkRuntimeInstances(t.ID, "DOCKER", items); e != nil {
				return nil, e
			}
			for _, link := range items[0].Associations {
				if runtimeBinding(t, items[0], link) == binding {
					p.LocationID, p.Binding = field(link, "locationId"), binding
					break
				}
			}
			if p.LocationID == "" {
				return nil, reject(409, "服务绑定或原容器已变化，请刷新后重新预览")
			}
		}
		stamp := now()
		receipt := uuid.NewString()
		if _, e = q.exec("delete from container_recreations where status='PREVIEW' and created_at<?", stamp-600000); e != nil {
			return nil, e
		}
		_, e = q.exec("insert into container_recreations(id,server_id,actor_id,engine_id,container_id,summary_json,fingerprint,status,step,cutover,message,created_at,updated_at) values(?,?,?,?,?,?,?,'PREVIEW','PREVIEW',0,'',?,?)", receipt, t.ID, q.user.ID, p.EngineID, id, encode(p), fingerprint, stamp, stamp)
		if e != nil {
			return nil, e
		}
		return q.recreationByID(t.ID, receipt)
	})
}
func (q *request) recreationByID(server, id string) (object, error) {
	rows, e := q.rows("select * from container_recreations where id=? and server_id=?", id, server)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "重建记录不存在")
	}
	return recoveryView(rows[0])
}

// Serialize admission with runtime actions even when different server records
// point at one daemon. The transaction ends before any remote mutation.
func (q *request) lockContainerMutation(engine, id, stagedReceipt string) error {
	if err := q.lock("docker:recreation:" + engine); err != nil {
		return err
	}
	var busy bool
	err := q.row(`select exists(select 1 from container_recreations
		where engine_id=? and status in ('RUNNING','RESTORING','NEEDS_RECOVERY')
		and (container_id=? or candidate_id=? or (candidate_id is null and id=?)))`,
		engine, id, id, optionalString(stagedReceipt)).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return reject(409, "该实例已有重建或恢复正在处理，请核对容器重建记录")
	}
	return nil
}

func (q *request) confirmContainer() (any, error) {
	id, server := chi.URLParam(q.Request, "receipt"), chi.URLParam(q.Request, "id")
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "重建记录 ID 无效")
	}
	// The server row orders concurrent confirmations, including a request targeting a staged candidate.
	if _, e := q.exec("update servers set name=name where id=?", server); e != nil {
		return nil, e
	}
	rows, e := q.rows("select * from container_recreations where id=? and server_id=?", id, server)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "重建记录不存在")
	}
	row := rows[0]
	if row["actor_id"] != q.user.ID {
		return nil, reject(403, "请使用自己生成的预览")
	}
	if row["status"] != "PREVIEW" {
		return recoveryView(row)
	}
	if !strings.HasPrefix(field(row, "fingerprint"), "go1:") {
		if q.api.SharedGraph == nil || q.api.SharedGraph.Proxy == nil {
			return nil, reject(409, "请重新生成预览")
		}
		return graphInvocation{q.raw}, nil
	}
	var created, _ = row["created_at"].(int64)
	if created <= now()-600000 {
		return nil, reject(409, "预览已过期，请重新预览")
	}
	var plan recreationPlan
	if json.Unmarshal([]byte(field(row, "summary_json")), &plan) != nil {
		return nil, reject(409, "重建记录无效，请重新预览")
	}
	if plan.Binding != "" || plan.LocationID != "" {
		t, e := q.dockerTarget()
		if e != nil {
			return nil, e
		}
		if e = q.checkRecreationBinding(t, plan, q.user.ID); e != nil {
			return nil, e
		}
	}
	if e = q.lockContainerMutation(field(row, "engine_id"), field(row, "container_id"), ""); e != nil {
		return nil, e
	}
	var busy bool
	if e = q.row(`select exists(select 1 from runtime_operations
		where type='DOCKER' and engine_id=? and instance_id=? and status='PROCESSING' and created_at>=?)`,
		row["engine_id"], row["container_id"], runtimeOperationCutoff()).Scan(&busy); e != nil {
		return nil, e
	}
	if busy {
		return nil, reject(409, "该实例有操作正在处理，请核对最近启停操作")
	}
	var claimed string
	e = q.row("update container_recreations set status='RUNNING',step='QUEUED',lease=?,updated_at=? where id=? and status='PREVIEW' returning id", "go-replace-queue-"+uuid.NewString(), now(), id).Scan(&claimed)
	if errors.Is(e, sql.ErrNoRows) {
		return q.recreationByID(server, id)
	}
	if e != nil {
		return nil, e
	}
	if e = q.audit("docker.recreation.start", "server", server, object{"operation": id, "original": row["container_id"]}); e != nil {
		return nil, e
	}
	return q.recreationByID(server, id)
}
func (a *API) ClaimReplacement(ctx context.Context) (func(context.Context), error) {
	work, e := a.ClaimRecovery(ctx)
	if work != nil || e != nil {
		return work, e
	}
	q := a.recoveryRequest(ctx)
	cutoff := now() - recoveryLeaseAge.Milliseconds()
	cond := "status='RUNNING' and (lease like 'go-replace-queue-%' or (lease like 'go-replace-run-%' and updated_at<?))"
	var id, previous string
	e = q.row("select id,lease from container_recreations where "+cond+" order by updated_at,id limit 1", cutoff).Scan(&id, &previous)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if strings.HasPrefix(previous, "go-replace-run-") {
		// The prior process could have dispatched a mutation. Reconcile; never replay create.
		_, e = q.exec("update container_recreations set status='RESTORING',lease=?,updated_at=? where id=? and lease=? and updated_at<?", "go-recovery-queue-"+uuid.NewString(), now(), id, previous, cutoff)
		return nil, e
	}
	lease := "go-replace-run-" + uuid.NewString()
	var claimed string
	e = q.row("update container_recreations set lease=?,step='VALIDATING',updated_at=? where id=? and lease=? and status='RUNNING' returning id", lease, now(), id, previous).Scan(&claimed)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return func(parent context.Context) { a.replaceContainer(parent, id, lease) }, nil
}
func (a *API) replaceContainer(parent context.Context, id, lease string) {
	ctx, stop := context.WithTimeout(parent, 160*time.Second)
	defer stop()
	q := a.recoveryRequest(ctx)
	rows, e := q.rows("select * from container_recreations where id=? and lease=? and status='RUNNING'", id, lease)
	if e != nil || len(rows) == 0 {
		return
	}
	row := rows[0]
	server := field(row, "server_id")
	var p recreationPlan
	e = json.Unmarshal([]byte(field(row, "summary_json")), &p)
	var result string
	if e == nil && (p.OriginalID != row["container_id"] || p.EngineID != row["engine_id"]) {
		e = errors.New("invalid receipt")
	}
	if e == nil {
		var targets []sshTarget
		targets, e = q.sshTargets([]string{server})
		if e == nil {
			t := targets[0]
			e = q.recreationEngine(ctx, t, func(d *dockerrecreation.Moby) error {
				if err := q.checkRecreationBinding(t, p, field(row, "actor_id")); err != nil {
					return err
				}
				var execErr error
				result, execErr = d.Replace(ctx, p.Preview, id, dockerEndpoint(t), field(row, "fingerprint"), func(step, candidate string, cutover bool) error {
					current, e := q.sshTargets([]string{server})
					if e != nil {
						return e
					}
					if dockerEndpoint(current[0]) != dockerEndpoint(t) {
						return errors.New("endpoint changed")
					}
					if step == "CREATING" || step == "STOPPING" || step == "RENAMING_ORIGINAL" {
						if err := q.checkRecreationBinding(t, p, field(row, "actor_id")); err != nil {
							return err
						}
					}
					var saved string
					return q.row("update container_recreations set step=?,candidate_id=coalesce(nullif(?,''),candidate_id),cutover=?,updated_at=? where id=? and status='RUNNING' and lease=? returning id", step, candidate, flag(cutover), now(), id, lease).Scan(&saved)
				})
				return execErr
			})
		}
	}
	if parent.Err() != nil {
		return
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	q = a.recoveryRequest(finish)
	tx, err := a.Database.BeginTx(finish, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	q.tx = tx
	var step string
	if err = q.row("select step from container_recreations where id=? and lease=?", id, lease).Scan(&step); err != nil {
		return
	}
	status := "SUCCEEDED"
	var next any
	if e != nil {
		result = "重建未完成，请核对执行步骤和引擎状态"
		var c *dockerrecreation.Conflict
		if errors.As(e, &c) {
			result = c.Error()
		}
		switch step {
		case "VALIDATING", "REJECTED":
			status = "FAILED"
		case "CREATING", "STOPPING":
			status = "RESTORING"
			next = "go-recovery-delay-" + uuid.NewString()
		default:
			status = "RESTORING"
			next = "go-recovery-queue-" + uuid.NewString()
		}
	}
	var applied string
	err = q.row("update container_recreations set status=?,lease=?,message=?,updated_at=? where id=? and status='RUNNING' and lease=? returning id", status, next, result, now(), id, lease).Scan(&applied)
	if err == nil && status == "SUCCEEDED" && p.LocationID != "" {
		// Keep historical entries, cursors and the selector. Make the new
		// instance eligible for collection even after the preview tab closes.
		_, err = q.exec("update service_log_sources set next_at=0 where id=? and server_id=? and enabled=1 and removed_at is null", p.LocationID, server)
		if err == nil {
			_, err = q.exec("update service_monitor_observations set next_at=0,lease=null,lease_until=0 where location_id=?", p.LocationID)
		}
	}
	if err == nil {
		err = q.audit("docker.recreation.result", "server", server, object{"operation": id, "status": status, "step": step, "oldId": p.OriginalID})
	}
	if err == nil {
		_ = tx.Commit()
	}
}
