package orchestrator

// RestartPending reports a container the engine is about to restart: Docker
// calls it restarting, and Podman calls it stopped, where one a user stopped
// ends up exited. Nobody else needs to start it.
func RestartPending(state, restartPolicy string) bool {
	switch state {
	case "restarting":
		return true
	case "stopped":
		return restartPolicy != "" && restartPolicy != "no"
	}
	return false
}
