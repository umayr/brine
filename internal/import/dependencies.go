package importer

import (
	"sort"

	"github.com/umayr/dill/internal/config"
	"gopkg.in/yaml.v3"
)

type dependencyEdge struct {
	service   string
	node      *yaml.Node // the dependency name, for diagnostics
	condition config.DependencyCondition
	policy    config.DependencyPolicy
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
			for _, key := range []string{"required", "restart"} {
				if v := opts[key]; v != nil {
					if v.Tag != "!!bool" || (v.Value != "true" && v.Value != "false") {
						return nil, problem(v, "dependency option requires a boolean")
					}
					if key == "required" {
						policy.Optional = v.Value == "false"
					} else if v.Value == "true" {
						return nil, problem(v, "depends_on restart: true is unsupported: Dill has no lifecycle restart propagation between services; remove it")
					}
				}
			}
			v := opts["condition"]
			value, err := literal(v, "dependency condition")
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
			edges[len(edges)-1].policy = policy
		}
	default:
		return nil, problem(n, "depends_on must be a list or mapping")
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].service < edges[j].service })
	return edges, nil
}
