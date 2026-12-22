package agentcmd

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/umayr/brine/dill/internal/hostagent"
)

func monitorMemoryEnabled(handler http.Handler) bool {
	s, ok := handler.(*hostagent.Server)
	return ok && s != nil && s.ContainerMemoryEnabled()
}

func monitorMetricsEnabled(handler http.Handler) bool {
	s, ok := handler.(*hostagent.Server)
	return ok && s != nil && s.ContainerMetricsEnabled()
}

// This metadata document describes configured routes, not execution outcomes or
// authority granted to its reader. Monitor and deployment credentials stay separate.
func writeHTTPSCapabilities(w http.ResponseWriter, backends []http.Handler, deployEnabled bool, grants httpsDeployGrants) {
	deployment := []string{}
	seen := map[string]bool{}
	if deployEnabled {
		for _, route := range httpsRoutes {
			if preparedPath(route.path) && !preparedHTTPSAvailable(backends[route.backend], route.path) {
				continue
			}
			if route.backend != httpsMonitor && backends[route.backend] != nil && grants[route.grant] && !seen[route.grant] {
				deployment = append(deployment, route.grant)
				seen[route.grant] = true
			}
		}
	}
	sort.Strings(deployment)
	monitor := []string{"capabilities", "inspect", "inventory", "logs", "session"}
	if monitorMemoryEnabled(backends[httpsMonitor]) {
		monitor = append(monitor, hostagent.ContainerMemoryCapability)
	}
	if monitorMetricsEnabled(backends[httpsMonitor]) {
		monitor = append(monitor, hostagent.ContainerMetricsCapability)
	}
	sort.Strings(monitor)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Schema     string   `json:"schema"`
		Monitor    []string `json:"monitor"`
		Deployment []string `json:"deployment_grants"`
	}{"dill.agent.capabilities.v1", monitor, deployment})
}
