package importer

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// left is what a conversion leaves out of a mapping: keys, as patterns of
// path.Match from the mapping down, with why. An empty reason is the usual one.
// Only what cannot lose data, open a container up or change what it runs is
// here. Everything else that is not converted is a problem.
type left map[string]string

const leftOutReason = "it is not converted, so add it to the recipe if the recipe has a setting for it"

var leftOfFile = left{
	"networks/*/labels":     "",
	"networks/*/attachable": "Dill has no Swarm",
}

var leftOfService = left{
	"x-*":      "Compose ignores it",
	"expose":   "services on one network reach every port of each other",
	"profiles": "this service is always deployed with the others",
	"scale":    "Dill runs one container of a service",
	"develop":  "it is for docker compose watch",
	"attach":   "it is for the output of docker compose up",

	"annotations": "", "blkio_config": "", "cpu_count": "", "cpu_percent": "", "cpu_period": "", "cpu_quota": "",
	"cpu_rt_period": "", "cpu_rt_runtime": "", "domainname": "", "external_links": "", "mac_address": "",
	"mem_swappiness": "", "memswap_limit": "", "oom_kill_disable": "", "oom_score_adj": "",
	"pull_policy": "", "pull_refresh_after": "", "storage_opt": "",

	"healthcheck/start_interval": "",
	"networks/*/priority":        "",
	"networks/*/gw_priority":     "",

	"deploy/replicas":                      "Dill runs one container of a service",
	"deploy/mode":                          "Dill has no Swarm",
	"deploy/endpoint_mode":                 "Dill has no Swarm",
	"deploy/labels":                        "Dill has no Swarm",
	"deploy/placement":                     "Dill has no Swarm",
	"deploy/update_config":                 "Dill has no Swarm",
	"deploy/rollback_config":               "Dill has no Swarm",
	"deploy/restart_policy":                "",
	"deploy/resources/limits/pids":         "",
	"deploy/resources/reservations/cpus":   "",
	"deploy/resources/reservations/memory": "",
}

func (l left) reason(at string) (string, bool) {
	for pattern, why := range l {
		if ok, _ := path.Match(pattern, at); ok {
			if why == "" {
				why = leftOutReason
			}
			return why, true
		}
	}
	return "", false
}

// takeOut returns the mapping n without what l leaves out, and a note for each.
// A setting that held nothing else goes too, but not a network, which is there
// for its name.
func (l left) takeOut(n *yaml.Node, at string) (*yaml.Node, []string) {
	if n.Kind != yaml.MappingNode {
		return n, nil
	}
	rest := *n
	rest.Content = nil
	var notes []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		name := path.Join(at, key.Value)
		if why, out := l.reason(name); out {
			notes = append(notes, fmt.Sprintf("%s on line %d is left out: %s.", strings.ReplaceAll(name, "/", "."), key.Line, why))
			continue
		}
		kept, inner := l.takeOut(value, name)
		notes = slices.Concat(notes, inner)
		if len(inner) > 0 && len(kept.Content) == 0 && path.Dir(name) != "networks" {
			continue
		}
		rest.Content = append(rest.Content, key, kept)
	}
	return &rest, notes
}
