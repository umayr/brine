package importer

import (
	"sort"

	"github.com/umayr/brine/dill/internal/config"
)

// checkReferences rejects cross-service semantics Dill cannot represent, with
// the line of the offending key. Dill's runtime validation would refuse the
// same inputs but cannot say where they came from.
func checkReferences(services map[string]service) error {
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := services[name]
		for _, e := range s.deps {
			target, ok := services[e.service]
			switch {
			case e.service == name:
				return problem(e.node, "depends_on names the service itself")
			case !ok && !e.policy.Optional:
				return problem(e.node, "depends_on names a service that is not declared in this file")
			case ok && e.condition == config.Completed && target.fields.restart != "" && target.fields.restart != "no":
				return problem(e.node, "service_completed_successfully needs a prerequisite with restart \"no\": Dill cannot express a job that restarts")
			}
		}
		if s.networkOwner == "" {
			continue
		}
		owner, ok := services[s.networkOwner]
		switch {
		case s.networkOwner == name || !ok:
			return problem(s.modeNode, "network_mode service: must name another service declared in this file")
		case owner.networkOwner != "":
			return problem(s.modeNode, "network_mode service: owner is itself a namespace consumer; Dill does not chain namespaces")
		case owner.networkMode != "":
			return problem(s.modeNode, "network_mode service: owner uses network_mode "+owner.networkMode+"; Dill cannot share that namespace")
		}
		var cfg config.Service
		owner.fields.apply(&cfg)
		if cfg.RequiresPrivilege() {
			return problem(s.modeNode, "network_mode service: owner is privileged; Dill does not share its namespace")
		}
		var consumer config.Service
		s.fields.apply(&consumer)
		if consumer.RequiresPrivilege() {
			return problem(s.modeNode, "network_mode service: a privileged service or one with dangerous cap_add cannot share a namespace in Dill")
		}
		for _, e := range s.deps {
			if e.service == s.networkOwner && (e.policy.Optional || e.condition == config.Completed) {
				return problem(e.node, "a service sharing the owner's network namespace needs a running, required prerequisite")
			}
		}
	}
	return nil
}
