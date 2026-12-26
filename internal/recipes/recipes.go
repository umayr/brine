// Package recipes holds the ready-made stacks built into Brine. A recipe is a
// fixed main.pkl and a form description; the submitted values are written to
// inputs.pkl, which main.pkl imports. No recipe code is evaluated to draw a
// form, and a secret is only ever named, never given.
package recipes

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/umayr/brine/internal/pkl"
)

// The types a field may have. Any other rejects the recipe.
const (
	typeString     = "string"
	typePort       = "port"
	typeSecretName = "secretName"
)

// MainFile is a created stack's entrypoint and InputsFile holds its values.
const (
	MainFile   = "main.pkl"
	InputsFile = "inputs.pkl"
)

// schemaMark stands in a recipe's main.pkl for the schema it amends.
const schemaMark = "@dill-schema@"

// Field is one input of a recipe's form. Every field is required.
type Field struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Help  string `json:"help"`
	Type  string `json:"type"`
	// Pattern is what a whole string value matches.
	Pattern string `json:"pattern,omitempty"`
	// Default is a number for a port and a string otherwise.
	Default json.RawMessage `json:"default"`
}

// Value is the default as the form shows it.
func (f Field) Value() string {
	var s string
	if json.Unmarshal(f.Default, &s) == nil {
		return s
	}
	return string(f.Default)
}

// IsPort reports whether the value is a port.
func (f Field) IsPort() bool { return f.Type == typePort }

// Recipe is one ready-made stack.
type Recipe struct {
	ID      string  `json:"recipe"`
	Version int     `json:"version"`
	Title   string  `json:"title"`
	Icon    string  `json:"icon"`
	Summary string  `json:"summary"`
	Fields  []Field `json:"fields"`
	main    string
}

//go:embed files
var files embed.FS

var (
	fieldName  = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,31}$`)
	secretName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	portValue  = regexp.MustCompile(`^[0-9]{1,5}$`)
)

var all = func() []Recipe {
	var out []Recipe
	for _, id := range []string{"postgres", "redis", "web"} {
		form, err := files.ReadFile("files/" + id + "/form.json")
		if err != nil {
			panic(err)
		}
		main, err := files.ReadFile("files/" + id + "/main.pkl")
		if err != nil {
			panic(err)
		}
		r, err := parse(form)
		if err != nil || r.ID != id {
			panic(fmt.Sprintf("recipe %s: %v", id, err))
		}
		r.main = string(main)
		out = append(out, r)
	}
	return out
}()

// parse reads a form description, refusing an unknown key or type, a field that
// is declared twice and a default its own rules refuse.
func parse(form []byte) (Recipe, error) {
	var r Recipe
	d := json.NewDecoder(bytes.NewReader(form))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return Recipe{}, err
	}
	seen := map[string]bool{}
	for _, f := range r.Fields {
		if !fieldName.MatchString(f.Name) || seen[f.Name] {
			return Recipe{}, fmt.Errorf("field %q: bad or repeated name", f.Name)
		}
		seen[f.Name] = true
		switch f.Type {
		case typeString:
			if _, err := regexp.Compile(f.Pattern); err != nil || f.Pattern == "" {
				return Recipe{}, fmt.Errorf("field %q needs a pattern", f.Name)
			}
		case typePort, typeSecretName:
			if f.Pattern != "" {
				return Recipe{}, fmt.Errorf("field %q takes no pattern", f.Name)
			}
		default:
			return Recipe{}, fmt.Errorf("field %q: unknown type %q", f.Name, f.Type)
		}
		if _, _, err := f.encode(f.Value()); err != nil {
			return Recipe{}, fmt.Errorf("field %q default: %w", f.Name, err)
		}
	}
	return r, nil
}

// All lists the recipes in the order they are offered.
func All() []Recipe { return all }

// Get returns the recipe of an id.
func Get(id string) (Recipe, bool) {
	for _, r := range all {
		if r.ID == id {
			return r, true
		}
	}
	return Recipe{}, false
}

// ValidSecretName reports whether name is one Dill accepts for a secret.
func ValidSecretName(name string) bool { return secretName.MatchString(name) }

// encode checks one value and returns its Pkl type and literal.
func (f Field) encode(value string) (kind, literal string, err error) {
	if value == "" {
		return "", "", fmt.Errorf("%s is required", f.Label)
	}
	switch f.Type {
	case typePort:
		n, e := strconv.Atoi(value)
		if !portValue.MatchString(value) || e != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("%s must be a port from 1 to 65535", f.Label)
		}
		return "Int", strconv.Itoa(n), nil
	case typeSecretName:
		if !ValidSecretName(value) {
			return "", "", fmt.Errorf("%s must be a lowercase letter, then up to 62 lowercase letters, digits or '-'", f.Label)
		}
	case typeString:
		// The pattern must match all of the value, however it is anchored.
		if !utf8.ValidString(value) || !regexp.MustCompile(`\A(?:`+f.Pattern+`)\z`).MatchString(value) {
			return "", "", fmt.Errorf("%s is not valid. %s", f.Label, f.Help)
		}
	}
	return "String", quote(value), nil
}

// quote writes a Pkl string literal that means exactly s. Every backslash is
// doubled, so nothing in s can begin an escape or an interpolation, \( ... ).
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteRune(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\u{%x}`, c)
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// UsesSecrets reports whether the recipe names a secret. Dill deploys such a
// stack only under a name of the same shape as a secret's.
func (r Recipe) UsesSecrets() bool {
	return slices.ContainsFunc(r.Fields, func(f Field) bool { return f.Type == typeSecretName })
}

// Problem is what is wrong with the value of one field, or with the stack's
// name when Field is empty.
type Problem struct{ Field, Why string }

// Build checks the values and returns the files of a stack called name, for an
// engine of "docker" or "podman", with the secrets the stack will need. Spaces
// around a value are dropped. Every refused value is reported.
func (r Recipe) Build(name, engine string, value func(field string) string) (out map[string]string, secrets []string, problems []Problem) {
	var inputs strings.Builder
	inputs.WriteString("// inputs.pkl: generated by Brine; safe to edit\n")
	if r.UsesSecrets() && !secretName.MatchString(name) {
		problems = append(problems, Problem{"", "Stack name must be a lowercase letter, then up to 62 lowercase letters, digits or '-', because this stack uses a secret"})
	}
	for _, f := range r.Fields {
		v := strings.TrimSpace(value(f.Name))
		kind, literal, err := f.encode(v)
		if err != nil {
			problems = append(problems, Problem{f.Name, err.Error()})
			continue
		}
		line := fmt.Sprintf("%s: %s = %s", f.Name, kind, literal)
		// pkl format breaks a line of more than 100 characters after the "=".
		if utf8.RuneCountInString(line) > 100 {
			line = fmt.Sprintf("%s: %s =\n  %s", f.Name, kind, literal)
		}
		inputs.WriteString(line + "\n")
		if f.Type == typeSecretName {
			secrets = append(secrets, v)
		}
	}
	if len(problems) > 0 {
		return nil, nil, problems
	}
	main := strings.Replace(pkl.WithStackName(r.main, name), schemaMark, pkl.SchemaURI, 1)
	if engine == "podman" {
		main = strings.Replace(main, `engine = "docker"`, `engine = "podman"`, 1)
	}
	return map[string]string{MainFile: main, InputsFile: inputs.String()}, secrets, nil
}
