package pkl

import (
	"regexp"
	"slices"
)

// VariablePrefix begins the name of a stack's variable in the environment that
// Dill reads a recipe with.
const VariablePrefix = "DILL_VAR_"

var (
	// A variable is read by one of the functions of dill:helpers, whatever name
	// the recipe imports them under, or from the environment itself.
	variableRead = regexp.MustCompile(`\b(?:variable|required|optional)\s*\(\s*"([A-Z][A-Z0-9_]*)"\s*[,)]|\bread\??\s*\(\s*"env:DILL_VAR_([A-Z0-9_]+)"\s*\)`)
	anyRead      = regexp.MustCompile(`\b(?:variable|required|optional)\s*\(|\bread[?*]?\s*\(`)
)

// Variables names the stack's variables that src reads, in their order and
// without VariablePrefix. only is whether it reads nothing else: no file, no
// other part of the environment, and no variable whose name is worked out.
// Comments and strings count too: whoever writes a recipe could hide a read as one.
func Variables(src string) (names []string, only bool) {
	found := variableRead.FindAllStringSubmatch(src, -1)
	for _, m := range found {
		if name := m[1] + m[2]; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, len(found) == len(anyRead.FindAllString(src, -1))
}
