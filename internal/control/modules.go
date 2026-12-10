package control

import (
	"fmt"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

func Modules(config string) (map[string]bool, error) {
	m := map[string]bool{}
	for _, v := range strings.Split(config, ",") {
		v = strings.TrimSpace(v)
		if v == "container-recovery" {
			m[v] = true
			continue
		}
		if v == "" {
			continue
		}
		if !slices.Contains([]string{"docker-inventory", "operation-plans", "command-input", "config-file-results", "task-logs", "auth", "credentials", "settings", "servers", "favorites", "git-catalog", "backups", "environment-sets", "deployment-config"}, v) {
			return nil, fmt.Errorf("unknown GO_CONTROL_MODULES entry %q", v)
		}
		m[v] = true
	}
	return m, nil
}
func (a *API) Register(r chi.Router, m map[string]bool, version string) {
	if m["docker-inventory"] {
		a.dockerInventory(r)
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
	}
	if m["deployment-config"] {
		a.projectWrites(r)
		a.archiveProjectResources(r)
		a.projectVariables(r)
		a.serviceRepositories(r)
		a.projectDefinitions(r)
		a.serviceWrites(r)
		a.deploymentConfig(r)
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
		a.settingsRoutes(r, version)
	}
	if m["container-recovery"] {
		a.recoveryRoutes(r)
	}
	if m["favorites"] {
		a.favorites(r)
	}
	if m["servers"] {
		a.serverRoutes(r)
		a.commandSubmissions(r)
		a.taskTargetRoutes(r)
		a.targetResourceRoutes(r)
	}
	if m["git-catalog"] {
		a.gitRoutes(r)
	}
}
