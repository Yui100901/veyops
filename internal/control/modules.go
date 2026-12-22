package control

import (
	"fmt"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

var availableModules = []string{
	"address-sampling", "agent-chat", "agent-policies", "agent-providers", "application-packages", "auth", "backups", "command-input", "config-file-results", "container-recovery", "container-recreation", "credentials",
	"deployment-config", "docker-inventory", "environment-sets", "execution-graphs", "external-jobs", "favorites", "fleet-submissions", "git-catalog",
	"image-downloads", "image-operations", "image-rebuilds", "inspection-history", "maintenance-windows", "monitor-capture", "monitor-sampling", "monitor-snapshots",
	"mount-directories", "notification-inbox", "notification-mail", "operation-plans", "operation-schedules", "registries", "resource-directory", "runtime-discovery",
	"servers", "service-log-collector", "service-log-views", "service-protection", "service-protection-jobs", "service-protection-scheduler",
	"service-sampling", "settings", "task-logs",
}

func ModuleNames() []string { return slices.Clone(availableModules) }

func Modules(config string) (map[string]bool, error) {
	m := map[string]bool{}
	if config == "*" {
		for _, name := range availableModules {
			m[name] = true
		}
		return m, nil
	}
	for _, v := range strings.Split(config, ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !slices.Contains(availableModules, v) {
			return nil, fmt.Errorf("unknown GO_CONTROL_MODULES entry %q", v)
		}
		m[v] = true
	}
	return m, nil
}
func (a *API) registerLegacy(r chi.Router, m map[string]bool, version string) {
	if m["resource-directory"] {
		a.resourceProviders(r)
	}
	if m["address-sampling"] {
		const probe = "service-addresses/{id}/probe"
		a.route(r, "GET", probe, 200, signed, (*request).getAddressProbe)
		a.route(r, "PATCH", probe, 200, operator, (*request).setAddressProbe)
		a.route(r, "GET", probe+"/history", 200, signed, (*request).probeSampleHistory)
		const path = probe + "/diagnostics"
		a.direct(r, "POST", path, 201, operator, (*request).startDiagnostic)
		a.route(r, "GET", path, 200, signed, (*request).diagnosticHistory)
	}
	if m["agent-chat"] {
		a.direct(r, "POST", "ai/chat", 201, signed, (*request).agentChat)
		a.direct(r, "POST", "ai/proposals/{id}/confirm", 201, operator, (*request).approveAgentAction)
		a.route(r, "POST", graphPrefix+"/ai-draft/apply", 201, operator, (*request).applyAgentGraph)
	}
	if m["agent-providers"] {
		a.agentProviderRoutes(r)
	}
	if m["agent-policies"] {
		a.agentPolicyRoutes(r)
		a.conversationRoutes(r)
		a.agentFailureRoutes(r)
	}
	if m["service-protection-jobs"] {
		a.protectionJobRoutes(r)
	}
	if m["mount-directories"] {
		a.direct(r, "POST", "monitoring/servers/{id}/capacity/reclaim-check", 201, operator, (*request).reclaimFiles)
		a.direct(r, "POST", "monitoring/servers/{id}/capacity/attribution", 201, operator, (*request).directoryAttribution)
		a.direct(r, "POST", "monitoring/servers/{id}/capacity/directories", 201, operator, (*request).directoryAttribution)
	}
	if m["application-packages"] {
		// Previews must use the same implementation as the worker that checks their fingerprints.
		if !a.MixedAppTransfers {
			a.direct(r, "POST", appImportPath, 201, admin, (*request).importApp)
			a.direct(r, "POST", dmImportPath, 201, admin, (*request).importApp)
			a.direct(r, "POST", "app-transfers/servers/{id}/backup-preview", 201, operator, (*request).backupAppPreview)
			a.direct(r, "POST", "app-transfers/servers/{id}/restore-preview", 201, operator, (*request).restoreAppPreview)
			a.direct(r, "POST", "app-transfers/tasks/{id}/retry-preview", 201, operator, (*request).retryAppPreview)
		}
		a.route(r, "GET", "app-transfers/servers/{id}/containers", 200, operator, (*request).transferContainers)
		a.route(r, "GET", "app-transfers/packages", 200, operator, (*request).packageList)
		a.route(r, "GET", "app-transfers/packages/{id}", 200, operator, (*request).packageDetail)
		a.route(r, "GET", "app-transfers/packages/{id}/compose", 200, operator, (*request).packageCompose)
		a.direct(r, "POST", "app-transfers/packages/{id}/export", 201, admin, (*request).packageTicket)
		a.direct(r, "GET", "app-transfers/packages/{id}/download/{ticket}", 200, admin, (*request).redeemPackage)
		a.route(r, "POST", "app-transfers/plans/{id}/confirm", 201, operator, (*request).confirmAppTransfer)
		a.route(r, "GET", "app-transfers/tasks", 200, operator, (*request).appTransfers)
		a.route(r, "GET", "app-transfers/tasks/{id}/items", 200, operator, (*request).appTransferItems)
		a.direct(r, "POST", "app-transfers/tasks/{id}/cleanup", 201, operator, (*request).cleanupAppTransfer)
		a.direct(r, "POST", packagePreviewPath, 200, admin, (*request).previewPackage)
		a.direct(r, "POST", "app-transfers/servers/{id}/media-target-check", 200, admin, (*request).checkPackageTargets)
	}
	if m["docker-inventory"] {
		a.dockerInventory(r)
		a.runtimeLogRoutes(r)
	}
	if m["image-downloads"] || m["image-operations"] {
		a.route(r, "GET", "images/exports/{taskId}/{serverId}", 200, operator, (*request).imageExportDownload)
	}
	if m["image-operations"] {
		a.direct(r, "POST", imagePreviewPath, 201, operator, (*request).previewImageImport)
		a.direct(r, "POST", "images/servers/{id}/imports/{upload}/confirm", 201, operator, (*request).confirmImageImport)
		a.direct(r, "POST", "images/operations/delete-preview", 201, operator, (*request).previewImageDeletion)
		a.direct(r, "POST", "images/operations", 201, operator, (*request).submitImages)
	}
	if m["image-rebuilds"] {
		a.direct(r, "POST", "projects/{project}/image-rebuilds/preview", 201, operator, (*request).previewRebuild)
		a.route(r, "POST", "projects/{project}/image-rebuilds/{preview}/execute", 201, operator, (*request).confirmImageRebuild)
	}
	if m["fleet-submissions"] {
		a.direct(r, "POST", "docker-fleet/preview", 201, operator, (*request).previewFleet)
		a.route(r, "GET", "docker-fleet", 200, operator, (*request).listFleetBatches)
		a.route(r, "GET", "docker-fleet/items/{id}/download", 200, operator, (*request).downloadFleetItem)
		a.direct(r, "POST", "docker-fleet/items/{id}/protect", 201, admin, (*request).protectFleetItem)
		a.route(r, "GET", "docker-fleet/{id}", 200, operator, (*request).fleetDetail)
		a.route(r, "POST", "docker-fleet/{id}/confirm", 201, operator, (*request).confirmFleet)
		a.direct(r, "POST", "docker-fleet/items/{id}/recheck", 200, admin, (*request).recheckFleetItem)
	}
	if m["inspection-history"] {
		a.inspectionViews(r)
		a.baselineWrites(r)
	}
	if m["monitor-capture"] {
		a.direct(r, "POST", "monitoring/servers/{host}/snapshots", 201, operator, (*request).captureSnapshot)
	}
	if m["monitor-snapshots"] {
		a.snapshotViews(r)
		a.hostMetrics(r)
		a.monitorPolicies(r)
	}
	if m["service-log-views"] || m["service-log-collector"] {
		a.logViews(r)
		a.monitorCatalogRoutes(r)
	}
	if m["runtime-discovery"] {
		a.discoveryRoutes(r)
	}
	if m["service-sampling"] {
		a.route(r, "GET", "service-monitor-activity", 200, signed, (*request).monitorActivity)
		a.serviceSampling(r)
	}
	if m["maintenance-windows"] {
		a.maintenanceWindows(r)
		a.incidentCases(r)
		a.incidentChanges(r)
	}
	if m["notification-inbox"] {
		a.notificationInbox(r)
	}
	if m["external-jobs"] {
		a.externalJobs(r)
	}
	if m["operation-schedules"] {
		a.scheduleHistory(r)
	}
	if m["operation-plans"] {
		a.operationPlans(r)
	}
	if m["command-input"] {
		a.commandInput(r)
	}
	if m["config-file-results"] {
		a.configFileResults(r)
		a.fileSubmissions(r)
	}
	if m["task-logs"] {
		a.taskLogs(r)
		a.route(r, "GET", "tasks", 200, signed, (*request).taskList)
		a.route(r, "POST", "tasks/{id}/cancel", 201, operator, (*request).cancelTask)
		a.direct(r, "DELETE", "tasks/{id}", 200, operator, (*request).archiveTask)
		a.route(r, "GET", "tasks/{id}", 200, signed, (*request).taskDetail)
		a.route(r, "GET", "tasks/center", 200, signed, taskCenter)
	}
	if m["service-protection"] {
		a.protectionRoutes(r)
	}
	if m["deployment-config"] {
		a.route(r, "GET", "deployments", 200, signed, (*request).deploymentRecords)
		a.route(r, "GET", "deployments/approvals", 200, admin, (*request).pendingReleaseApprovals)
		a.route(r, "GET", "projects/{project}/services/{service}/environments/{environment}/source-reviews", 200, signed, (*request).sourceReviewHistory)
		a.projectReads(r)
		a.projectWrites(r)
		a.archiveProjectResources(r)
		a.projectVariables(r)
		a.serviceRepositories(r)
		a.projectDefinitions(r)
		a.serviceWrites(r)
		a.deploymentConfig(r)
		a.route(r, "GET", "projects/{project}/services/{service}/delivery-status", 200, signed, (*request).serviceDeliveryStatus)
		a.route(r, "GET", "projects/{project}/services/{service}/version-checks", 200, signed, (*request).releaseVersionIndex)
		a.direct(r, "POST", "projects/{project}/services/{service}/version-checks", 201, operator, newReleaseChecks().create)
		a.route(r, "GET", "projects/{project}/services/{service}/version-checks/{report}", 200, signed, (*request).releaseVersionReport)
	}
	if m["environment-sets"] {
		a.environmentRoutes(r)
	}
	if m["backups"] {
		a.backupRoutes(r)
	}
	if m["auth"] {
		a.authRoutes(r)
		a.auditRoutes(r)
	}
	if m["credentials"] {
		a.credentialRoutes(r)
		a.credentialConsumers(r)
	}
	if m["settings"] {
		a.route(r, "GET", "modules", 200, signed, (*request).moduleCapabilities)
		a.direct(r, "GET", "modules/manage", 200, admin, readSnapshot(admin, (*request).moduleManagement))
		a.direct(r, "GET", "modules/changes/{revision}", 200, admin, readSnapshot(admin, (*request).moduleHistoryImpact))
		a.direct(r, "POST", "modules/preflight", 200, admin, readSnapshot(admin, (*request).modulePreflight))
		a.direct(r, "POST", "modules/apply", 200, admin, (*request).applyModuleChange)
		a.settingsRoutes(r, version)
		a.runRetentionRoutes(r)
		a.artifactCatalogRoutes(r)
		a.route(r, "GET", "artifact-retention/jobs/{id}", 200, admin, (*request).cleanupJob)
		a.route(r, "POST", "artifact-retention/jobs/{id}/retry", 201, admin, (*request).cleanupJob)
		a.route(r, "GET", "dashboard", 200, signed, (*request).dashboard)
	}
	if m["container-recreation"] {
		a.recreationRoutes(r)
	}
	if m["container-recovery"] || m["container-recreation"] {
		a.recoveryRoutes(r)
	}
	if m["favorites"] {
		a.favorites(r)
	}
	if m["servers"] {
		a.serverRoutes(r)
		a.nodeCatalogRoutes(r)
		a.nodeRoutes(r)
		a.commandSubmissions(r)
		a.taskTargetRoutes(r)
		a.targetResourceRoutes(r)
	}
	if m["registries"] {
		a.registryRoutes(r)
	}
	if m["execution-graphs"] {
		a.graphDraftRoutes(r)
		a.graphRunDetailRoutes(r)
		a.graphRunCommandRoutes(r)
	}
	if m["git-catalog"] {
		a.gitRoutes(r)
	}
}
