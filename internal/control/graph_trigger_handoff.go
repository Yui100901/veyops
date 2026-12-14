package control

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// A legacy rule can be inspected, paused and re-saved by an administrator.
// Its old enabled flag alone must never authorize a probe, follow a new
// publication, or consume a scheduled delivery slot.
const triggerApprovalRequired = "触发器尚未授权，请管理员核对执行目标和凭据，预检并保存规则"

// Match loadRule before counting rules or taking scheduler slots. Soft
// deletion keeps the rules for history, but administrators cannot edit them.
const activeGraphRules = "execution_graph_triggers where enabled=1 and project_id in (select id from projects where deleted_at is null and id<>'" + systemProject + "')"

func approvedTrigger(cfg object) bool {
	return planHash.MatchString(field(cfg, "planPin"))
}

// Filter before LIMIT so an old backlog cannot starve new, reviewed rules.
// This is only a prefilter. The dispatcher revalidates the exact plan hash.
func (a *API) approvedTriggerSQL() string {
	if a.Database.Dialect == "postgres" {
		return "coalesce(config_json::jsonb->>'planPin','') ~ '^[0-9a-f]{64}$'"
	}
	return "(case when json_valid(config_json) then coalesce(length(json_extract(config_json,'$.planPin'))=64 and json_extract(config_json,'$.planPin') not glob '*[^0-9a-f]*',false) else false end)"
}

// Legacy dispatchers committed an event before scheduling its runs. Go
// commits both together and cannot safely reconstruct a half-finished event.
// Only the explicit offline check also reports enabled, unreviewed rules.
// Keep the UI available to administrators who need to reauthorize them.
func (a *API) CheckTriggerHandoff(ctx context.Context, offline bool) error {
	check := func(query, message string) error {
		rows, err := a.Database.QueryContext(ctx, "select id,count(*) over() from "+query+" order by id limit 5")
		if err != nil {
			return errors.New("无法检查图触发器交接，请核对数据库迁移和规则配置")
		}
		defer rows.Close()
		var count int64
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id, &count); err != nil {
				return err
			}
			ids = append(ids, fmt.Sprintf("%.48q", id))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("存在 %d 个%s。ID（最多 5 个）为 %s", count, message, strings.Join(ids, "，"))
		}
		return nil
	}
	events := check("execution_graph_trigger_events where status='PENDING'", "旧版待派发触发事件（PENDING），请先在旧执行端核查并排空")
	if !offline {
		return events
	}
	return errors.Join(events, check(activeGraphRules+" and not ("+a.approvedTriggerSQL()+")", "已启用但尚未授权的触发器，请先暂停，切换后由管理员预检并启用"))
}
