package control

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

type inspectionPlan struct {
	automaticGrants          map[string]bool
	due                      *inspectionSlot
	group, groupName         string
	reference, referenceName string
	fields                   []string
	version                  float64
	approved                 object
	hosts                    []sshTarget
}

func (q *request) prepareInspection(b object, due *inspectionSlot) (inspectionPlan, error) {
	plan := inspectionPlan{due: due}
	group := field(b, "groupId")
	var ids []string
	var err error
	if _, ok := b["groupId"]; ok {
		if id, e := uuid.Parse(group); e != nil || len(group) != 36 {
			return plan, reject(400, "服务器分组编号无效")
		} else {
			group = id.String()
		}
	}
	if _, ok := b["serverIds"]; ok {
		ids, err = fileIDs(b["serverIds"], false)
		if err != nil {
			return plan, err
		}
		if len(ids) < 2 {
			return plan, reject(400, "手选盘点至少需要两台服务器")
		}
	}
	if group == "" && len(ids) == 0 {
		return plan, reject(400, "请选择分组或服务器")
	}
	var baseline object
	var members []string
	if group != "" {
		if err = q.graphLock(); err != nil {
			return plan, err
		}
		members, err = q.serverGroupIDs([]string{group}, false)
		if err != nil {
			return plan, err
		}
		baseline, err = q.lockedBaseline(group)
		if err != nil {
			return plan, err
		}
		if due != nil {
			var valid bool
			if e := q.row(`select exists(select 1 from configuration_baselines b join configuration_schedule_guard l on l.id=1
      where b.group_id=? and b.version=? and b.current_version=1 and b.next_at=? and b.interval_minutes=? and l.owner=? and l.expires_at>?)`, group, due.version, due.due, due.interval, due.owner, now()).Scan(&valid); e != nil {
				return plan, e
			}
			if !valid {
				return plan, reject(409, "定期盘点已暂停或发生变化")
			}
		}
		err = q.row("select name from server_groups where id=?", group).Scan(&plan.groupName)
		if errors.Is(err, sql.ErrNoRows) {
			return plan, reject(404, "服务器分组不存在")
		}
		if err != nil {
			return plan, err
		}
		plan.group = group
		if baseline != nil {
			plan.version = baseline["version"].(float64)
		}
	}
	if expected, ok := b["expectedBaselineVersion"]; ok {
		if group == "" || !inRange(expected, 0, 2147483647, true) {
			return plan, reject(400, "无效的基线版本")
		}
		if expected != plan.version {
			return plan, reject(409, "基线已更新，请刷新后重新盘点")
		}
	}
	if group != "" {
		if ids == nil {
			ids = members
		} else {
			for _, id := range ids {
				if !slices.Contains(members, id) {
					return plan, reject(400, "手选服务器须属于所选基线分组")
				}
			}
		}
	}
	plan.hosts, err = q.fileRoster("", ids)
	if err != nil {
		return plan, err
	}
	if due != nil && len(plan.hosts) > 0 {
		rows, e := q.rows("select s.id from servers s join credentials c on c.id=s.credential_id where s.id in ("+q.listParam()+") and s.is_active=1 and c.status='ACTIVE' and c.nonce=s.automatic_execution_credential_nonce", encode(ids))
		if e != nil {
			return plan, e
		}
		plan.automaticGrants = map[string]bool{}
		for _, r := range rows {
			plan.automaticGrants[field(r, "id")] = true
		}
	}
	plan.fields = configurationFields
	if ref, ok := b["referenceServerId"]; ok {
		id, e := uuid.Parse(field(b, "referenceServerId"))
		if ref == nil || e != nil {
			return plan, reject(400, "无效参考机")
		}
		plan.reference = id.String()
	} else if baseline != nil {
		plan.approved = baseline
		plan.reference = field(baseline, "referenceServerId")
		plan.referenceName = field(baseline, "referenceServerName")
		plan.fields = nil
		for _, key := range items(baseline["fields"]) {
			plan.fields = append(plan.fields, key.(string))
		}
	} else {
		plan.reference = plan.hosts[0].ID
	}
	if plan.approved == nil {
		i := slices.IndexFunc(plan.hosts, func(t sshTarget) bool { return t.ID == plan.reference })
		if i < 0 {
			return plan, reject(400, "参考服务器必须在盘点范围内")
		}
		plan.referenceName = plan.hosts[i].Name
	}
	if f, ok := b["fields"]; ok {
		var fields []string
		for _, v := range items(f) {
			k, ok := v.(string)
			if !ok || !slices.Contains(plan.fields, k) || slices.Contains(fields, k) {
				return plan, reject(400, "所选字段无效或不在基线内")
			}
			fields = append(fields, k)
		}
		if len(fields) == 0 {
			return plan, reject(400, "请选择盘点字段")
		}
		plan.fields = fields
	}
	return plan, nil
}

func (q *request) runInspection() (any, error) {
	b, err := q.body("groupId", "serverIds", "fields", "referenceServerId", "expectedBaselineVersion")
	if err != nil {
		return nil, err
	}
	var p inspectionPlan
	_, err = q.jobTransaction(func() (any, error) {
		var e error
		p, e = q.prepareInspection(b, nil)
		return nil, e
	})
	if err != nil {
		return nil, err
	}
	samples, err := q.sampleInspection(p)
	if err != nil {
		return nil, err
	}
	return q.write(operator, false, func(q *request) (any, error) { return q.saveInspection(p, samples) })
}

func (q *request) sampleInspection(p inspectionPlan) ([]configurationSample, error) {
	samples := make([]configurationSample, len(p.hosts))
	var workers errgroup.Group
	limit := sampleConcurrency()
	workers.SetLimit(limit)
	for i, t := range p.hosts {
		if p.due != nil && !p.automaticGrants[t.ID] {
			samples[i] = missingSample(t, "缺少自动执行凭据授权")
			continue
		}
		workers.Go(func() error {
			reader := *q
			s, err := reader.collectConfiguration(t, limit, p.due != nil)
			samples[i] = s
			return err
		})
	}
	err := workers.Wait()
	return samples, err
}

func (q *request) saveInspection(p inspectionPlan, samples []configurationSample) (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	current, err := q.lockedBaseline(p.group)
	if err != nil {
		return nil, err
	}
	if p.group != "" && (current == nil && p.version != 0 || current != nil && current["version"] != p.version) {
		return nil, reject(409, "盘点期间基线已更新，请重新盘点")
	}
	source := "MANUAL"
	if p.due != nil {
		source = "SCHEDULED"
		ok, e := q.finishInspectionSlot(*p.due)
		if !ok || e != nil {
			return nil, e
		}
	}
	if p.group != "" && current == nil {
		var exists bool
		if e := q.row("select exists(select 1 from server_groups where id=?)", p.group).Scan(&exists); e != nil {
			return nil, e
		}
		if !exists {
			return nil, reject(409, "盘点期间分组已删除")
		}
	}
	var group, groupName, version any
	scope := "manual"
	if p.group != "" {
		group, groupName, scope = p.group, p.groupName, p.group
	}
	values := object{}
	for i, t := range p.hosts {
		s := &samples[i]
		if len(s.Facts) > 0 {
			allowed, e := q.inspectionHostAllowed(t, p.due != nil)
			if e != nil {
				return nil, e
			}
			if !allowed {
				*s = missingSample(t, "采集期间服务器身份已变化")
			}
		}
		if t.ID == p.reference && p.approved == nil {
			for _, k := range p.fields {
				if v, ok := s.Facts[k]; ok {
					values[k] = v
				}
			}
		}
	}
	var referenceKey string
	if p.approved != nil {
		version = p.version
		referenceKey = "baseline:" + strconv.Itoa(int(p.version))
		for _, k := range p.fields {
			if v := obj(p.approved["values"])[k]; v != nil {
				values[k] = v
			}
		}
	} else {
		ordered := make([]any, len(configurationFields))
		for i, k := range configurationFields {
			ordered[i] = values[k]
		}
		referenceKey = fmt.Sprintf("%x", sha256.Sum256([]byte(encode([]any{p.reference, ordered}))))
	}
	counts := map[string]int{"MATCH": 0, "DRIFT": 0, "UNKNOWN": 0}
	hosts := make([]object, 0, len(samples))
	for i, s := range samples {
		h, e := q.recordInspectionHost(scope, referenceKey, p.fields, values, s)
		if e != nil {
			return nil, e
		}
		h["targetIdentity"] = dockerEndpoint(p.hosts[i])
		counts[field(h, "status")]++
		hosts = append(hosts, h)
	}
	id, at := uuid.NewString(), now()
	summary := object{"id": id, "groupId": group, "groupName": groupName, "createdAt": at, "source": source, "baselineVersion": version, "referenceServerId": p.reference, "referenceServerName": p.referenceName, "counts": counts}
	report := maps.Clone(summary)
	report["fields"], report["values"], report["hosts"], report["groupVersionAtSampling"] = p.fields, values, hosts, p.version
	if _, err = q.exec("insert into configuration_inspections(id,group_id,created_at,summary_json,report_json) values(?,?,?,?,?)", id, group, at, encode(summary), encode(report)); err != nil {
		return nil, err
	}
	if p.due != nil {
		return report, nil
	}
	return report, q.audit("configuration.inspection.create", "configuration-inspection", id, object{"groupId": group, "serverCount": len(hosts), "DRIFT": counts["DRIFT"], "MATCH": counts["MATCH"], "UNKNOWN": counts["UNKNOWN"]})
}
