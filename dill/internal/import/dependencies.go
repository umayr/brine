package importer

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

type dependencyEdge struct {
	service   string
	node      *yaml.Node // the dependency name, for diagnostics
	link      bool       // from links, not depends_on
	condition config.DependencyCondition
	policy    config.DependencyPolicy
	restart   bool // Compose restart: true
}

func parseDependencies(n *yaml.Node) ([]dependencyEdge, error) {
	if n == nil {
		return nil, nil
	}
	var edges []dependencyEdge
	seen := map[string]bool{}
	add := func(node *yaml.Node, condition config.DependencyCondition) error {
		name, err := literal(node, "dependency name")
		if err != nil || !serviceName.MatchString(name) || seen[name] {
			return problem(node, "invalid or duplicate dependency name")
		}
		seen[name] = true
		edges = append(edges, dependencyEdge{service: name, node: node, condition: condition})
		return nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, node := range n.Content {
			if err := add(node, config.Started); err != nil {
				return nil, err
			}
		}
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			opts, err := mapping(n.Content[i+1], "dependency", "condition", "required", "restart")
			if err != nil {
				return nil, err
			}
			var policy config.DependencyPolicy
			restart := false
			for _, key := range []string{"required", "restart"} {
				if v := opts[key]; v != nil {
					if v.Tag != "!!bool" || (v.Value != "true" && v.Value != "false") {
						return nil, problem(v, "dependency option requires a boolean")
					}
					if key == "required" {
						policy.Optional = v.Value == "false"
					} else if v.Value == "true" {
						// Compose also restarts on its own restart command, which
						// Dill does not: render says so.
						restart, policy.OnReplace = true, "restart"
					}
				}
			}
			v := cmp.Or(opts["condition"], n.Content[i])
			value, err := literal(opts["condition"], "dependency condition")
			if opts["condition"] == nil {
				return nil, problem(v, "dependency condition must be an explicit string")
			}
			if err != nil {
				return nil, err
			}
			var condition config.DependencyCondition
			switch value {
			case "service_started":
				condition = config.Started
			case "service_healthy":
				condition = config.Healthy
			case "service_completed_successfully":
				condition = config.Completed
			default:
				return nil, problem(v, "unsupported dependency condition")
			}
			if err := add(n.Content[i], condition); err != nil {
				return nil, err
			}
			edges[len(edges)-1].policy, edges[len(edges)-1].restart = policy, restart
		}
	default:
		return nil, problem(n, "depends_on must be a list or mapping")
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].service < edges[j].service })
	return edges, nil
}

// addLinks reads links. A service waits for those it links to, as in Compose,
// and reaches them by name on their network.
func (s *service) addLinks(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		return problem(n, "links must be a list")
	}
	var note strings.Builder
	note.WriteString(fmt.Sprintf("links on line %d is left out: services on one network reach each other by name", n.Line))
	for _, item := range n.Content {
		link, err := literal(item, "link")
		if err != nil {
			return err
		}
		name, alias, _ := strings.Cut(link, ":")
		if !serviceName.MatchString(name) {
			return problem(item, "invalid link")
		}
		if alias != "" && alias != name {
			note.WriteString(fmt.Sprintf(". Where the app uses %s, write %s", alias, name))
		}
		if !slices.ContainsFunc(s.deps, func(e dependencyEdge) bool { return e.service == name }) {
			s.deps = append(s.deps, dependencyEdge{service: name, node: item, link: true, condition: config.Started})
		}
	}
	s.notes = append(s.notes, note.String()+".")
	return nil
}

func dependencyLines(edges []dependencyEdge) line {
	out := open("dependsOn")
	for _, edge := range edges {
		entry := short(key(edge.service), setString("condition", string(edge.condition)))
		if edge.policy.Optional {
			entry.body = append(entry.body, set("required", atom("false")))
		}
		if edge.policy.OnReplace != "" {
			entry.body = append(entry.body, setString("onReplace", edge.policy.OnReplace))
		}
		if edge.restart {
			entry.note("Compose restart: true also restarts this service on `docker compose restart` of")
			entry.note("the dependency; Dill only acts when up replaces the dependency.")
		}
		out.body = append(out.body, entry)
	}
	return out
}
