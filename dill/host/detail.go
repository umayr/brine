package host

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/umayr/brine/dill/internal/config"
)

// Shorter values are left in detail text: removing every "1" or "on" would make
// it unreadable.
const minRedactedBytes = 4

const redacted = "[redacted]"

// knownValues lists what must not leave in detail text: the variables, and the
// environment values of an evaluated configuration. Longest first, so that one
// containing another is removed whole.
//
// A value that is the name of the stack, of a service or of a container of the
// recipe is not one of them: those names are shown everywhere, and hiding them
// turns a path such as /srv/stacks/web into one nobody can read. public adds
// names the caller knows to those the configuration itself gives.
func knownValues(variables map[string]string, evaluated []byte, public ...string) []string {
	var values []string
	names := map[string]bool{}
	for _, name := range public {
		names[name] = true
	}
	add := func(value string) {
		for _, line := range append(strings.Split(value, "\n"), value) {
			if line = strings.TrimSpace(line); len(line) >= minRedactedBytes {
				values = append(values, line)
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
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(values)
}

// detail removes the known values from text and bounds it.
func detail(text string, values []string) string {
	return cut(remove(text, values), MaxDetailBytes)
}

func remove(text string, values []string) string {
	for _, value := range values {
		text = strings.ReplaceAll(text, value, redacted)
	}
	return strings.ToValidUTF8(text, "")
}

func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func diagnostics(found []config.Diagnostic, values []string) []Diagnostic {
	var out []Diagnostic
	for _, d := range found[:min(len(found), MaxDiagnostics)] {
		out = append(out, Diagnostic{File: d.File, Line: d.Line, Column: d.Column, Message: cut(remove(d.Message, values), MaxDiagnosticMessageBytes)})
	}
	return out
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Reason: ReasonTimeout}
	}
	return &Error{Reason: ReasonCancelled}
}
