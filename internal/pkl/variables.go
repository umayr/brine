package pkl

import (
	"regexp"
	"strings"
)

// VariablePrefix begins the name of a stack's variable in the environment that
// Dill reads a recipe with.
const VariablePrefix = "DILL_VAR_"

var (
	// A variable is read by one of the functions of dill:helpers, whatever name
	// the recipe imports them under, or from the environment itself.
	variableRead = regexp.MustCompile(`\b(?:variable|required|optional)\s*\(\s*"([A-Z][A-Z0-9_]*)"\s*[,)]|\bread\??\s*\(\s*"env:DILL_VAR_([A-Z0-9_]+)"\s*\)`)
	readHere     = regexp.MustCompile(`^(?:` + variableRead.String() + `)`)
	helperWord   = regexp.MustCompile(`\b(?:variable|required|optional)\b`)
	// readCall is whatever can be a call that reads: Pkl takes a comment or a
	// semicolon between a name and its parenthesis.
	readCall = regexp.MustCompile("\\bread(?:[?*]|[\\s;]*[(/])|\\b(?:variable|required|optional)(?:`|[\\s;]*[(/])")
	// writtenDefault is a default that says its own value.
	writtenDefault = regexp.MustCompile(`\bvariable\s*\(\s*"([A-Z][A-Z0-9_]*)"\s*,\s*(-?[0-9]+|true|false|"[^"\\\n\r]*")\s*,?\s*\)`)
)

// Variables names the stack's variables that src reads, in their order and
// without VariablePrefix. only is whether it reads nothing else: no file, no
// other part of the environment, and no variable whose name is worked out.
// Calls in comments and strings count too: whoever writes a recipe could hide a
// read as one.
func Variables(src string) (names []string, only bool) {
	found := variableRead.FindAllStringSubmatch(src, -1)
	seen := map[string]bool{}
	for _, m := range found {
		if name := m[1] + m[2]; !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names, len(found) == len(readCall.FindAllString(src, -1))
}

// NamesVariable is whether src begins with a read that Variables takes a name
// from.
func NamesVariable(src string) bool { return readHere.MatchString(src) }

// OtherUses are where src has the name of one of the functions of dill:helpers
// that read a variable, and not as Variables reads it.
func OtherUses(src string) (at []int) {
	for _, m := range helperWord.FindAllStringIndex(src, -1) {
		if !NamesVariable(src[m[0]:]) {
			at = append(at, m[0])
		}
	}
	return at
}

// Defaults are the values that src writes out for variables that are not set,
// by name. A variable with two different ones has none.
func Defaults(src string) map[string]string {
	out, differ := map[string]string{}, []string{}
	for _, m := range writtenDefault.FindAllStringSubmatch(src, -1) {
		value := strings.Trim(m[2], `"`)
		if old, ok := out[m[1]]; ok && old != value {
			differ = append(differ, m[1])
		}
		out[m[1]] = value
	}
	for _, name := range differ {
		delete(out, name)
	}
	return out
}
