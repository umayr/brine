package importer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/umayr/dill/internal/config"
	"gopkg.in/yaml.v3"
)

type serviceFields struct {
	command, entrypoint []string
	labels              map[string]string
	user, restart       string
}

func parseServiceFields(m map[string]*yaml.Node) (serviceFields, error) {
	var f serviceFields
	for key, dst := range map[string]*[]string{"command": &f.command, "entrypoint": &f.entrypoint} {
		if n := m[key]; n != nil {
			v, err := stringVector(n, key)
			if err != nil {
				return f, err
			}
			*dst = v
		}
	}
	if f.entrypoint != nil && f.command == nil {
		return f, problem(m["entrypoint"], "entrypoint requires an explicit command")
	}
	if n := m["labels"]; n != nil {
		if n.Kind != yaml.MappingNode {
			return f, problem(n, "labels must be a mapping")
		}
		f.labels = make(map[string]string)
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			key, err := literal(k, "label key")
			if err != nil {
				return f, err
			}
			value, err := interpolated(v, "label value")
			if err != nil {
				return f, err
			}
			if key == "" || strings.HasPrefix(key, "dill.") {
				return f, problem(k, "empty or reserved label key")
			}
			f.labels[key] = value
		}
	}
	if n := m["user"]; n != nil {
		v, err := interpolated(n, "user")
		if err != nil {
			return f, err
		}
		f.user = v
	}
	if n := m["restart"]; n != nil {
		v, err := literal(n, "restart")
		if err != nil {
			return f, err
		}
		switch v {
		case "no", "always", "on-failure", "unless-stopped":
			f.restart = v
		default:
			return f, problem(n, "unsupported restart policy")
		}
	}
	return f, nil
}

func stringVector(n *yaml.Node, key string) ([]string, error) {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, problem(n, fmt.Sprintf("%s must be a non-empty string array", key))
	}
	out := make([]string, len(n.Content))
	for i, item := range n.Content {
		v, err := interpolated(item, "arguments")
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	if out[0] == "" {
		return nil, problem(n, "first argument must not be empty")
	}
	return out, nil
}

func (f serviceFields) apply(s *config.Service) {
	s.Command = f.command
	s.Entrypoint = f.entrypoint
	s.Labels = f.labels
	s.User = f.user
	s.Restart = f.restart
}

func (f serviceFields) render(b *strings.Builder) {
	if f.command != nil {
		b.WriteString("      command = ")
		renderStringVector(b, f.command)
		b.WriteByte('\n')
	}
	if f.entrypoint != nil {
		b.WriteString("      entrypoint = ")
		renderStringVector(b, f.entrypoint)
		b.WriteByte('\n')
	}
	if f.labels != nil {
		b.WriteString("      labels = new {\n")
		keys := make([]string, 0, len(f.labels))
		for k := range f.labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("        [")
			b.WriteString(pklString(k))
			b.WriteString("] = ")
			b.WriteString(pklValue(f.labels[k]))
			b.WriteByte('\n')
		}
		b.WriteString("      }\n")
	}
	if f.user != "" {
		b.WriteString("      user = ")
		b.WriteString(pklValue(f.user))
		b.WriteByte('\n')
	}
	if f.restart != "" {
		b.WriteString("      restart = ")
		b.WriteString(pklString(f.restart))
		b.WriteByte('\n')
	}
}

func renderStringVector(b *strings.Builder, a []string) {
	b.WriteString("List(")
	for i, s := range a {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pklValue(s))
	}
	b.WriteByte(')')
}
