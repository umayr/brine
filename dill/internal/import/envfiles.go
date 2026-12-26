package importer

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// EnvFile is a file a service's env_file names. Required is set unless every
// use of it has required: false.
type EnvFile struct {
	Name     string
	Required bool
}

// projectEnvFile is the file Compose also reads to fill in ${...}.
const projectEnvFile = ".env"

type envRef struct {
	name     string
	required bool
	at       *yaml.Node
	service  string
}

// takeEnvFiles removes env_file from a service and returns what it names.
func takeEnvFiles(service *yaml.Node) (*yaml.Node, []envRef, error) {
	var value *yaml.Node
	rest := *service
	rest.Content = nil
	for i := 0; i+1 < len(service.Content); i += 2 {
		if service.Content[i].Value == "env_file" {
			value = service.Content[i+1]
			continue
		}
		rest.Content = append(rest.Content, service.Content[i], service.Content[i+1])
	}
	if value == nil {
		return service, nil, nil
	}
	items := []*yaml.Node{value}
	switch value.Kind {
	case yaml.SequenceNode:
		items = value.Content
	case yaml.MappingNode:
		return &rest, nil, problem(value, "env_file must be a path or a list")
	}
	var refs []envRef
	for _, item := range items {
		ref := envRef{required: true, at: item}
		file := item
		if item.Kind == yaml.MappingNode {
			m, err := mapping(item, "env_file", "path", "required")
			if err != nil {
				return &rest, nil, err
			}
			if file = m["path"]; file == nil {
				return &rest, nil, problem(item, "env_file needs a path")
			}
			if n := m["required"]; n != nil {
				if ref.required, err = parseBool(n, "env_file required"); err != nil {
					return &rest, nil, err
				}
			}
		}
		name, err := literal(file, "env_file path")
		if err != nil {
			return &rest, nil, err
		}
		if name == "" || strings.ContainsAny(name, "\r\n\x00") || path.Clean(name) == "." {
			return &rest, nil, problem(item, "env_file path must name a file")
		}
		ref.name = path.Clean(name)
		refs = append(refs, ref)
	}
	return &rest, refs, nil
}

// listEnvFiles lists what the services name, each once.
func listEnvFiles(refs []envRef) []EnvFile {
	var out []EnvFile
	at := map[string]int{}
	for _, ref := range refs {
		i, seen := at[ref.name]
		if !seen {
			i, at[ref.name] = len(out), len(out)
			out = append(out, EnvFile{Name: ref.name})
		}
		out[i].Required = out[i].Required || ref.required
	}
	return out
}

// readEnvFiles parses what was given for the files named, and records what is
// missing or cannot be read.
func readEnvFiles(c *collector, refs []envRef, given map[string]string) map[string]map[string]string {
	read := map[string]map[string]string{}
	add := func(p *Problem) {
		if !c.full() {
			c.found = append(c.found, p)
		}
	}
	for _, file := range listEnvFiles(refs) {
		ref := refs[slices.IndexFunc(refs, func(r envRef) bool { return r.name == file.Name })]
		if file.Required && given[file.Name] == "" {
			add(&Problem{Line: ref.at.Line, Service: ref.service, Field: "env_file", Needs: file.Name,
				Message: "the contents of " + file.Name + " are needed", Advice: "Paste or choose the file."})
			continue
		}
		values, problems := parseEnvFile(given[file.Name])
		for _, p := range problems {
			add(&Problem{File: file.Name, Line: p.line, Field: "env_file", Message: p.message,
				Advice: "Change that line in what you pasted."})
		}
		read[file.Name] = values
	}
	return read
}

// maxVariableName is the longest name given to a value of an env file.
const maxVariableName = 64

// variableFor spells a name of an env file as a variable name: capital letters,
// digits and _, starting with a letter.
func variableFor(name string) string {
	name = strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(name))
	if name == "" || name[0] < 'A' || name[0] > 'Z' || strings.HasPrefix(name, "DILL_VAR_") {
		name = "V_" + name
	}
	return name[:min(len(name), maxVariableName)]
}

// useValues puts what the env files and the engine give each service into its
// environment, as reads of variables. It returns the values of those variables
// and which of them look like secrets. environment wins over both, the engine
// over env_file, and a later file over an earlier one.
//
// A name keeps one variable for as long as its value is the same. ${...} is
// filled in by Compose from .env and nothing else of these files, so a name the
// Compose file reads takes its value from there; a service that gets another
// value, or one from another file, gets a variable named after it.
func useValues(order []string, services map[string]service, names map[string]string, refs []envRef, read, reported map[string]map[string]string) (map[string]string, []Secret, error) {
	values := map[string]string{}
	var secrets []Secret
	for name, env := range reported {
		if _, ok := services[name]; !ok {
			return nil, nil, fmt.Errorf("compose: values are given for a service that is not in the file")
		}
		for key := range env {
			if key == "" || strings.ContainsAny(key, "=\x00") {
				return nil, nil, fmt.Errorf("compose: an environment name is not one an engine takes")
			}
		}
	}
	// taken holds a variable's value, or nil when the reader has to set it.
	taken := map[string]*string{}
	emptyCounts := emptyVariables(services)
	for _, v := range findVariables(services) {
		name := cmp.Or(names[v.Name], v.Name)
		taken[name] = nil
		// An empty value is left unset where the recipe cannot tell the two
		// apart as Compose does.
		if value, ok := read[projectEnvFile][v.Name]; ok && (value != "" || emptyCounts[v.Name]) {
			taken[name], values[name] = &value, value
		}
	}
	for _, name := range order {
		given := map[string]string{}
		for _, ref := range refs {
			if ref.service == name {
				maps.Copy(given, read[ref.name])
			}
		}
		maps.Copy(given, reported[name])
		s := services[name]
		for _, key := range slices.Sorted(maps.Keys(given)) {
			if _, set := s.env[key]; set {
				continue
			}
			value := given[key]
			variable := variableFor(key)
			for n := 1; ; n++ {
				held, used := taken[variable]
				if !used || held != nil && *held == value {
					break
				}
				variable = variableFor(name + "_" + key)
				if n > 1 {
					suffix := fmt.Sprintf("_%d", n)
					variable = variable[:min(len(variable), maxVariableName-len(suffix))] + suffix
				}
			}
			taken[variable], values[variable] = &value, value
			if s.env == nil {
				s.env = map[string]string{}
			}
			s.env[key] = "${" + variable + "}"
			if looksSecret(key, value) {
				secrets = append(secrets, Secret{Service: name, Key: key, Variable: variable})
			}
			if variable != key {
				if s.renamed == nil {
					s.renamed = map[string]string{}
				}
				s.renamed[key] = variable
			}
		}
		services[name] = s
	}
	return values, secrets, nil
}
