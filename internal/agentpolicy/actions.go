package agentpolicy

// IsWrite identifies proposal-producing tools whose use is restricted by the write policy.
func IsWrite(name string) bool {
	switch name {
	case "manage_image", "execute_command", "run_pipeline", "run_execution_flow", "initialize_component", "publish_source_branch", "open_pull_request":
		return true
	}
	return false
}
