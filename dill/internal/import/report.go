package importer

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// Result is a converted Compose file and what its reader should know about it.
type Result struct {
	Pkl []byte
	// Variables are what the recipe reads from the environment.
	Variables []Variable
	// Secrets are the values written into the recipe that look like secrets.
	Secrets []Secret
	// Notes are the comments in the recipe.
	Notes []string
	// Volumes are the engine names of the volumes pinned with PinVolumes.
	Volumes []string
	// Folders are the relative sources the recipe binds, such as "./data".
	Folders []string
	// Project is the Compose project name used to pin them.
	Project string
	// EnvFiles are the files env_file names. It is set even when the file cannot
	// be converted, so that they can be asked for.
	EnvFiles []EnvFile
	// Values are what EnvFiles give the variables, by name. They are in no
	// other field and not in the recipe.
	Values map[string]string
	// Quadlet is set for a recipe made from Quadlet files.
	Quadlet *Quadlet
}

// Variable is a variable the recipe reads. Required is set unless every use of
// it says what an unset value means.
type Variable struct {
	Name     string
	Required bool
}

// Secret is where a value that looks like a secret is. It never holds the
// value. Without Variable it is written in the recipe.
type Secret struct {
	Service string
	Key     string
	Line    int
	// Variable is what the recipe reads it from.
	Variable string
}

var (
	secretName  = regexp.MustCompile(`(?i)pass(word|wd)?($|_)|_pw$|secret|token|api_?key|private_?key|access_?key|credential|(^|_)auth($|_)`)
	urlPassword = regexp.MustCompile(`://[^/\s:@]*:[^/\s@]+@`)
)

// plainText reports whether a Compose string writes text into the recipe, as
// opposed to reading all of it from variables.
func plainText(s string) bool {
	parts, err := parseTemplate(s)
	if err != nil {
		return s != ""
	}
	var literal func([]tmplPart) bool
	literal = func(parts []tmplPart) bool {
		return slices.ContainsFunc(parts, func(p tmplPart) bool {
			if p.name == "" {
				return p.lit != ""
			}
			return !strings.HasSuffix(p.op, "?") && literal(p.arg)
		})
	}
	return literal(parts)
}

// looksSecret is whether an entry's name or value is one of a secret. A name
// ending in _FILE names where a secret is, not the secret.
func looksSecret(key, value string) bool {
	named := secretName.MatchString(key) && !strings.HasSuffix(strings.ToUpper(key), "_FILE")
	return named || urlPassword.MatchString(value)
}

// findSecrets looks at a service's environment and labels. lines holds the line
// of each, by key.
func findSecrets(name string, s service, lines map[string]int) []Secret {
	var out []Secret
	add := func(key, value string) {
		if looksSecret(key, value) && plainText(value) {
			out = append(out, Secret{Service: name, Key: key, Line: lines[key]})
		}
	}
	for _, values := range []map[string]string{s.env, s.fields.labels} {
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			add(key, values[key])
		}
	}
	for _, argument := range append(slices.Clone(s.fields.entrypoint), s.fields.command...) {
		if urlPassword.MatchString(argument) && plainText(argument) {
			out = append(out, Secret{Service: name, Key: "command", Line: lines["command"]})
			break
		}
	}
	return out
}

// keyLines finds the line of each environment and label entry of a service.
func keyLines(node *yaml.Node) map[string]int {
	lines := map[string]int{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Value == "command" {
			lines["command"] = key.Line
		}
		if key.Value != "environment" && key.Value != "labels" {
			continue
		}
		for j := 0; j < len(value.Content); j++ {
			item := value.Content[j]
			name, _, _ := strings.Cut(item.Value, "=")
			lines[name] = item.Line
			if value.Kind == yaml.MappingNode {
				j++
			}
		}
	}
	return lines
}

// findVariables lists what the fields that interpolate read, by the names the
// Compose file has.
func findVariables(services map[string]service) []Variable {
	required := map[string]bool{}
	eachVariable(services, func(p tmplPart, nested, address bool) {
		required[p.name] = required[p.name] || strings.HasSuffix(p.op, "?") || p.op == "" && !nested && !address
	})
	out := make([]Variable, 0, len(required))
	for name, r := range required {
		out = append(out, Variable{Name: name, Required: r})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// emptyVariables are those for which Compose, and the recipe, take an empty
// value otherwise than an unset one.
func emptyVariables(services map[string]service) map[string]bool {
	out := map[string]bool{}
	eachVariable(services, func(p tmplPart, nested, address bool) {
		if p.op == "-" || p.op == "+" || !address && (p.op == "?" || p.op == "" && !nested) {
			out[p.name] = true
		}
	})
	return out
}

// eachVariable calls visit for each variable the fields that interpolate read.
// nested says it is in the default or alternative of another, and address that
// it stands alone for the host address of a port.
func eachVariable(services map[string]service, visit func(p tmplPart, nested, address bool)) {
	var walk func(parts []tmplPart, nested, address bool)
	walk = func(parts []tmplPart, nested, address bool) {
		for _, p := range parts {
			if p.name != "" {
				visit(p, nested, address)
			}
			walk(p.arg, true, false)
		}
	}
	read := func(address bool, values ...string) {
		for _, v := range values {
			if parts, err := parseTemplate(v); err == nil {
				walk(parts, false, address && anyAddress(parts))
			}
		}
	}
	for _, s := range services {
		read(false, s.image, s.fields.user)
		read(false, s.fields.command...)
		read(false, s.fields.entrypoint...)
		for _, v := range s.env {
			read(false, v)
		}
		for _, p := range s.ports {
			read(true, p.host)
			read(false, p.published, p.target)
		}
		for _, m := range s.mounts {
			if m.variable {
				read(false, m.source)
			}
		}
		for _, v := range s.fields.labels {
			read(false, v)
		}
		if s.health != nil {
			read(false, s.health.test...)
		}
	}
}

// recipeVariable is a name dill:helpers takes.
var recipeVariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// spellVariables gives each variable of the Compose file its name in the
// recipe: its own where dill:helpers takes it, else one in capital letters that
// no other has.
func spellVariables(found []Variable) map[string]string {
	out, taken := map[string]string{}, map[string]bool{}
	for _, v := range found {
		if recipeVariable.MatchString(v.Name) {
			out[v.Name], taken[v.Name] = v.Name, true
		}
	}
	for _, v := range found {
		if out[v.Name] != "" {
			continue
		}
		name := variableFor(v.Name)
		for n := 2; taken[name]; n++ {
			suffix := fmt.Sprintf("_%d", n)
			name = variableFor(v.Name)
			name = name[:min(len(name), maxVariableName-len(suffix))] + suffix
		}
		out[v.Name], taken[name] = name, true
	}
	return out
}

// comments collects the recipe's own comments, joining consecutive lines.
func comments(pkl []byte) []string {
	var out []string
	joined := false
	for _, line := range strings.Split(string(pkl), "\n") {
		text, comment := strings.CutPrefix(strings.TrimSpace(line), "//")
		text = strings.TrimSpace(text)
		switch {
		case comment && joined:
			out[len(out)-1] += " " + text
		case comment:
			out = append(out, text)
		}
		// A note ends with a full stop.
		joined = comment && !strings.HasSuffix(text, ".")
	}
	return out
}

func relativeFolders(services map[string]service) []string {
	var out []string
	for _, s := range services {
		for _, m := range s.mounts {
			if m.relative {
				out = append(out, m.source)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func pinnedNames(pinned map[string]pinNote, declarations map[string]config.VolumeDeclaration) []string {
	out := make([]string, 0, len(pinned))
	for key := range pinned {
		out = append(out, declarations[key].Name)
	}
	sort.Strings(out)
	return out
}
