package bootstrap

import (
	"context"
	"errors"
	"fmt"

	"github.com/Yui100901/veyops/internal/modules"

	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// Build the same claim filter for the check, startup and the actual worker.
// The mixed deployment leaves graph and dedicated transfer jobs with Nest.
func workerQueue(api *control.API, modules map[string]bool, standalone bool) *taskworker.Queue {
	q := taskworker.NewQueue(api.Database)
	q.Plan = api.Plan
	q.ConfigFiles = api.Plan.Installed("operations")
	q.CheckNodeCommand = api.CheckNodeCommand
	q.CommandBatches = api
	q.Schedules = modules["operation-schedules"]
	q.ImageDownloads = modules["image-downloads"] || modules["image-operations"]
	q.ImageOperations = modules["image-operations"]
	if standalone {
		if (api.Plan == nil && modules["servers"]) || (api.Plan != nil && api.Plan.Potential().Allows("task", "NODE_ACTION")) {
			q.NodeActions = api
		}
		q.AppTransfers = modules["application-packages"]
		q.DockerFleet = modules["fleet-submissions"]
		q.ServiceProtection = modules["service-protection-jobs"]
		q.ImageRebuilds = modules["image-rebuilds"]
		q.GraphCommands = api.Plan.Installed("flows")
		if api.Plan.Installed("ai") {
			if api.Plan.Installed("operations") {
				q.CheckAgentRepair = api.CheckAgentRepair
			}
			q.CheckAgentAction = api.CheckAgentAction
			if api.Plan.Potential().Allows("subscription", "task.failure") {
				q.RecordAgentFailure = api.RecordAgentFailure
			}
		}
	}
	return q
}

// CheckStandalone opens only the read connection. It neither acquires a
// worker lease nor initializes administrators, schedules, or other resources.
func CheckStandalone(ctx context.Context) error {
	db, err := database(ctx, true)
	if err != nil {
		return err
	}
	defer db.Close()
	p, err := modules.LoadPlan()
	if err != nil {
		return err
	}
	api := control.New(db, false)
	api.Plan = p
	if err := api.RestoreModules(ctx); err != nil {
		return err
	}
	return checkProductHandoff(ctx, api, p.Legacy(control.ModuleNames()), true)
}

func checkProductHandoff(ctx context.Context, api *control.API, flags map[string]bool, offline bool) error {
	q := workerQueue(api, flags, true)
	// Always check future and in-flight work before changing the product boundary.
	strict := offline || len(api.Plan.Names()) != len(modules.Definitions())
	if e := q.CheckHandoff(ctx, strict); e != nil {
		return fmt.Errorf("请恢复原模块组合并排空受影响任务再切换。%w", e)
	}
	if !api.Plan.Has("flows") {
		var count int
		exclude := ""
		if api.Plan.Draining("flows") {
			exclude = fmt.Sprintf(" and not (status='CANCEL_REQUESTED' and exists(select 1 from module_drain_work d where d.kind='RUN' and d.work_id=execution_flow_runs.id and d.revision=%d))", api.Plan.Revision())
		}
		err := api.Database.QueryRowContext(ctx, `select (select count(*) from execution_flow_runs where deleted_at is null and status in ('QUEUED','WAITING','RUNNING','CANCEL_REQUESTED','WAITING_APPROVAL')`+exclude+`)+(select count(*) from execution_graph_trigger_events where status='PENDING')`).Scan(&count)
		if err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("执行链模块 flows 仍有 %d 个待处理运行或事件，请恢复 flows 完成或取消后重试", count)
		}
		return nil
	}
	var runs error
	if strict {
		runs = graphadvance.New(api.Database).CheckHandoff(ctx)
	}
	return errors.Join(runs, api.CheckTriggerHandoff(ctx, offline))
}
