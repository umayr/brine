package config

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// Shorter values are left in detail text: removing every "1" or "on" would make
// it unreadable.
const minRedactedBytes = 4

// KnownValues lists what must not leave in detail text: the variables, and the
// environment values of an evaluated configuration. Longest first, so that one
// containing another is removed whole.
//
// A value that is the name of the stack, of a service or of a container of the
// recipe is not one of them: those names are shown everywhere, and hiding them
// turns a path such as /srv/stacks/web into one nobody can read. public adds
// names the caller knows to those the configuration itself gives.
func KnownValues(variables map[string]string, evaluated []byte, public ...string) []string {
	var values []string
	names := map[string]bool{}
	for _, name := range public {
		names[name] = true
	}
	add := func(value string) {
		for _, line := range append(strings.Split(value, "\n"), value) {
			if line = strings.TrimSpace(line); len(line) >= minRedactedBytes {
				// As it is, and as Pkl and Go quote it.
				quoted := strconv.Quote(line)
				values = append(values, line, pklEscapes.Replace(line), quoted[1:len(quoted)-1])
			}
		}
	}
	for _, value := range variables {
		add(value)
	}
	var walk func(node any, environment bool)
	walk = func(node any, environment bool) {
		switch node := node.(type) {
		case map[string]any:
			for key, child := range node {
				if !environment {
					switch child := child.(type) {
					case map[string]any:
						if key == "services" {
							for service := range child {
								names[service] = true
							}
						}
					case string:
						if key == "containerName" {
							names[child] = true
						}
					}
				}
				walk(child, environment || key == "environment")
			}
		case []any:
			for _, child := range node {
				walk(child, environment)
			}
		case string:
			if environment {
				add(node)
			}
		}
	}
	var tree any
	if json.Unmarshal(evaluated, &tree) == nil {
		// The stack's own name, as the configuration gives it.
		if root, ok := tree.(map[string]any); ok {
			if inner, ok := root["config"].(map[string]any); ok {
				root = inner
			}
			if name, ok := root["name"].(string); ok {
				names[name] = true
			}
		}
		walk(tree, false)
	}
	values = slices.DeleteFunc(values, func(value string) bool { return names[value] })
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	return slices.Compact(values)
}

// pklEscapes is how Pkl writes a string between quotes.
var pklEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// Redact removes the known values from text. Pkl cuts a long string it quotes
// and ends it with "...", so the start of a value goes too where a line ends so.
func Redact(text string, values []string) string {
	for _, value := range values {
		text = strings.ReplaceAll(text, value, "[redacted]")
	}
	if !strings.Contains(text, "...") {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if shown, ok := strings.CutSuffix(line, "..."); ok {
			lines[i] = withoutStart(shown, values) + "..."
		}
	}
	return strings.Join(lines, "\n")
}

// withoutStart is text without the start of a value that it ends in.
func withoutStart(text string, values []string) string {
	for _, value := range values {
		for n := min(len(value), len(text)); n >= minRedactedBytes; n-- {
			if strings.HasSuffix(text, value[:n]) {
				return text[:len(text)-n] + "[redacted]"
			}
		}
	}
	return text
}
