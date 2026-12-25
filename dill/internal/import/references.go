package importer

import (
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
)

// checkReferences rejects cross-service semantics Dill cannot represent, with
// the line of the offending key. Dill's runtime validation would refuse the
// same inputs but cannot say where they came from.
func checkReferences(c *collector, services map[string]service) {
	for _, name := range slices.Sorted(maps.Keys(services)) {
		s := services[name]
		check := func() (string, error) {
			for _, e := range s.deps {
				target, ok := services[e.service]
				switch {
				case e.link && (!ok || e.service == name):
					return "links", problem(e.node, "links must name another service of this file")
				case e.service == name:
					return "depends_on", problem(e.node, "depends_on names the service itself")
				case !ok && !e.policy.Optional:
					return "depends_on", problem(e.node, "depends_on names a service that is not declared in this file")
				case ok && e.condition == config.Healthy && target.health != nil && target.health.disabled:
					return "depends_on", problem(e.node, "service_healthy needs a health check, and the other service turns its own off")
				case ok && e.condition == config.Completed && target.fields.restart != "" && target.fields.restart != "no":
					return "depends_on", problem(e.node, "service_completed_successfully needs a prerequisite with restart \"no\": Dill cannot express a job that restarts")
				}
			}
			if s.networkOwner == "" {
				return "", nil
			}
			owner, ok := services[s.networkOwner]
			switch {
			case s.networkOwner == name || !ok:
				return "network_mode", problem(s.modeNode, "network_mode service: must name another service declared in this file")
			case owner.networkOwner != "":
				return "network_mode", problem(s.modeNode, "network_mode service: owner is itself a namespace consumer; Dill does not chain namespaces")
			case owner.networkMode != "":
				return "network_mode", problem(s.modeNode, "network_mode service: owner uses network_mode "+owner.networkMode+"; Dill cannot share that namespace")
			}
			var cfg config.Service
			owner.fields.apply(&cfg)
			if cfg.RequiresPrivilege() {
				return "network_mode", problem(s.modeNode, "network_mode service: owner is privileged; Dill does not share its namespace")
			}
			var consumer config.Service
			s.fields.apply(&consumer)
			if consumer.RequiresPrivilege() {
				return "network_mode", problem(s.modeNode, "network_mode service: a privileged service or one with dangerous cap_add cannot share a namespace in Dill")
			}
			for _, e := range s.deps {
				if e.service == s.networkOwner && (e.policy.Optional || e.condition == config.Completed) {
					return "depends_on", problem(e.node, "a service sharing the owner's network namespace needs a running, required prerequisite")
				}
			}
			return "", nil
		}
		if field, err := check(); err != nil {
			c.add(err, name, field, nil)
		}
	}
}
