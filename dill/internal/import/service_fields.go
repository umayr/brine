package importer

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

type serviceFields struct {
	command, entrypoint []string
	labels              map[string]string
	rewritten           map[string]bool // labels Compose writes differently
	user, restart       string
	restartRetries      *int
	resources           resourceFields
	process             processFields
	runtime             runtimeFields
}

func parseServiceFields(m map[string]*yaml.Node) (serviceFields, error) {
	var f serviceFields
	for key, dst := range map[string]*[]string{"command": &f.command, "entrypoint": &f.entrypoint} {
		if n := m[key]; n != nil {
			// Only command accepts the shell form, which Compose splits into words.
			if key == "command" && n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
				words, err := splitShellCommand(n.Value)
				if err != nil {
					return f, problem(n, err.Error())
				}
				for _, w := range words {
					if err := checkTemplate(w); err != nil {
						return f, problem(n, "command: "+strings.TrimPrefix(err.Error(), "invalid interpolation: "))
					}
				}
				if words[0] == "" {
					return f, problem(n, "first argument must not be empty")
				}
				*dst = words
				continue
			}
			v, err := stringVector(n, key)
			if err != nil {
				return f, err
			}
			*dst = v
		}
	}
	// An entrypoint without a command is accepted: Compose, Docker and Podman
	// all reset the image command when the entrypoint is overridden, and Dill
	// sends no command in that case.
	if n := m["labels"]; n != nil {
		f.labels, f.rewritten = make(map[string]string), map[string]bool{}
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				key, err := literal(k, "label key")
				if err != nil {
					return f, err
				}
				value, rewritten, err := "", false, error(nil)
				// Compose passes a label with no value as empty.
				if v.Kind != yaml.ScalarNode || v.Tag != "!!null" {
					value, rewritten, err = composeText(v, "label value")
				}
				if err != nil {
					return f, err
				}
				if key == "" || strings.HasPrefix(key, "dill.") {
					return f, problem(k, "empty or reserved label key")
				}
				f.labels[key], f.rewritten[key] = value, rewritten
			}
		case yaml.SequenceNode:
			for _, item := range n.Content {
				key, v, err := splitPair(item, "label")
				if err != nil {
					return f, err
				}
				if key == "" || strings.HasPrefix(key, "dill.") {
					return f, problem(item, "empty or reserved label key")
				}
				if _, dup := f.labels[key]; dup {
					return f, problem(item, "duplicate label")
				}
				value, err := interpolated(v, "label value")
				if err != nil {
					return f, err
				}
				f.labels[key] = value
			}
		default:
			return f, problem(n, "labels must be a mapping or a list of key=value strings")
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
		policy, count, counted := strings.Cut(v, ":")
		switch policy {
		case "no", "always", "on-failure", "unless-stopped":
			f.restart = policy
		default:
			return f, problem(n, "unsupported restart policy")
		}
		if counted {
			if policy != "on-failure" {
				return f, problem(n, "only on-failure accepts a retry count")
			}
			// Digits only: no sign, space or empty value.
			parsed, err := strconv.ParseUint(count, 10, 31)
			if err != nil {
				return f, problem(n, "invalid restart retry count")
			}
			retries := int(parsed)
			f.restartRetries = &retries
		}
	}
	var err error
	if f.resources, err = parseResourceFields(m); err != nil {
		return f, err
	}
	if f.process, err = parseProcessFields(m); err != nil {
		return f, err
	}
	if f.runtime, err = parseRuntimeFields(m); err != nil {
		return f, err
	}
	for _, c := range f.process.capDrop {
		if slices.Contains(f.resources.capAdd, c) {
			return f, problem(m["cap_drop"], "a capability cannot be in both cap_add and cap_drop")
		}
	}
	return f, nil
}

// splitPair splits a list-form `KEY=value` entry on the first `=`. The key
// must be a literal (no `$`). The returned node is a copy of the entry holding
// only the value, so it can go through interpolated() with the entry's line.
// An entry without `=` is rejected: Compose would pass the host variable
// through, which the importer does not support.
func splitPair(item *yaml.Node, label string) (string, *yaml.Node, error) {
	if item == nil || item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
		return "", nil, problem(item, label+" must be an explicit string")
	}
	key, value, ok := strings.Cut(item.Value, "=")
	if !ok {
		return "", nil, problem(item, label+" must be KEY=value; entries without = (host passthrough) are not supported")
	}
	if strings.Contains(key, "$") {
		return "", nil, problem(item, label+" key does not support $ or interpolation")
	}
	v := *item
	v.Value = value
	return key, &v, nil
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
	s.RestartRetries = f.restartRetries
	f.resources.apply(s)
	f.process.apply(s)
	f.runtime.apply(s)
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
	if f.restartRetries != nil {
		fmt.Fprintf(b, "      restartRetries = %d\n", *f.restartRetries)
	}
	f.resources.render(b)
	f.process.render(b)
	f.runtime.render(b)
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
