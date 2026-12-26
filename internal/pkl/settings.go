package pkl

import (
	"regexp"
	"slices"
	"strings"
)

// Setting is one that a template declares for the stacks that amend it.
type Setting struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Doc  string `json:"doc,omitempty"`
}

// A declaration at the start of a line, as pkl format writes those of a module,
// with its doc comment and annotations. What is local, const or fixed is not one.
var declaration = regexp.MustCompile(`(?m)((?:^(?:///|@).*\n)*)^(?:hidden[ \t]+)?([A-Za-z_]\w*)[ \t]*:[ \t]*(.+)$`)

// TemplateSettings are the settings that the templates of the recipe at name
// declare. read is as AmendsDill has it.
func TemplateSettings(name string, read func(string) (string, error)) []Setting {
	src, err := read(name)
	if err != nil {
		return nil
	}
	var out []Setting
	builtOnDill(name, src, read, func(template string) {
		for _, m := range declaration.FindAllStringSubmatch(template, -1) {
			if slices.ContainsFunc(out, func(s Setting) bool { return s.Name == m[2] }) {
				continue
			}
			var doc []string
			for line := range strings.Lines(m[1]) {
				if text, ok := strings.CutPrefix(line, "///"); ok {
					doc = append(doc, strings.TrimSpace(text))
				}
			}
			kind, _, _ := strings.Cut(m[3], " = ")
			out = append(out, Setting{m[2], strings.TrimSpace(kind), strings.Join(doc, "\n")})
		}
	})
	return out
}
