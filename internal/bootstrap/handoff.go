package bootstrap

import (
	"context"
	"errors"

	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// Build the same claim filter for the check, startup and the actual worker.
// The mixed deployment leaves graph and dedicated transfer jobs with Nest.
func workerQueue(api *control.API, modules map[string]bool, standalone bool) *taskworker.Queue {
	q := taskworker.NewQueue(api.Database)
	q.ConfigFiles = true
	q.CheckNodeCommand = api.CheckNodeCommand
	q.Schedules = modules["operation-schedules"]
	q.ImageDownloads = modules["image-downloads"] || modules["image-operations"]
	q.ImageOperations = modules["image-operations"]
	if standalone {
		if modules["servers"] {
			q.NodeActions = api
		}
		q.AppTransfers = modules["application-packages"]
		q.DockerFleet = modules["fleet-submissions"]
		q.ServiceProtection = modules["service-protection-jobs"]
		q.ImageRebuilds = modules["image-rebuilds"]
		q.GraphCommands = true
		q.CheckAgentRepair = api.CheckAgentRepair
		q.CheckAgentAction = api.CheckAgentAction
		q.RecordAgentFailure = api.RecordAgentFailure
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
	modules, err := control.Modules("*")
	if err != nil {
		return err
	}
	api := control.New(db, false)
	q := workerQueue(api, modules, true)
	return errors.Join(q.CheckHandoff(ctx, true), graphadvance.New(db).CheckHandoff(ctx), api.CheckTriggerHandoff(ctx, true))
}
