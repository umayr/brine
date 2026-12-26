package pkl

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
)

var enginePattern = regexp.MustCompile(`(?m)\bengine\s*=\s*"(docker|podman)"`)

// DeclaredEngine returns the first Docker-compatible engine declared in Pkl
// source, ignoring commented-out declarations.
func DeclaredEngine(src string) string {
	match := enginePattern.FindStringSubmatch(stripComments(src))
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

func stripComments(src string) string {
	var out strings.Builder
	out.Grow(len(src))

	inLineComment := false
	inBlockComment := false
	inString := false
	escaped := false

	for i := 0; i < len(src); i++ {
		ch := src[i]
		next := byte(0)
		if i+1 < len(src) {
			next = src[i+1]
		}

		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				out.WriteByte(ch)
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inString {
			out.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}

		if ch == '/' && next == '/' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '"' {
			inString = true
		}
		out.WriteByte(ch)
	}

	return out.String()
}

// parentPattern is the clause that names what a module is built on: its amends
// or its extends, which may follow its module clause on the same line.
var parentPattern = regexp.MustCompile("(?m)^[ \\t]*(?:(?:open[ \\t]+)?module[ \\t]+[\\w.`]+[ \\t]+)?(amends|extends)[ \\t]+\"([^\"]*)\"")

// maxParents bounds the files that stand between a recipe and Dill's schema.
const maxParents = 8

// AmendsDill reports whether the module at name, a slash path in a repository, is
// a recipe: it amends Dill's schema, or a local file that reaches the schema by
// amends and extends. A template, which extends, is none. read reads a file of
// the repository; it follows no link and nothing is evaluated.
func AmendsDill(name string, read func(string) (string, error)) bool {
	src, err := read(name)
	if err != nil {
		return false
	}
	match := parentPattern.FindStringSubmatch(stripComments(src))
	return match != nil && match[1] == "amends" && builtOnDill(name, src, read, func(string) {})
}

// builtOnDill follows what the module src at name is built on, through local
// files, and reports whether that ends at Dill's schema. It gives each of those
// files to visit, the nearest first.
func builtOnDill(name, src string, read func(string) (string, error), visit func(string)) bool {
	for range maxParents + 1 {
		match := parentPattern.FindStringSubmatch(stripComments(src))
		if match == nil {
			return false
		}
		target := match[2]
		if isDill(target) {
			return true
		}
		// Anything with a scheme, from the top or out of the repository is not
		// followed.
		if strings.Contains(target, ":") || path.IsAbs(target) || strings.HasPrefix(target, "...") {
			return false
		}
		if name = path.Join(path.Dir(name), target); !fs.ValidPath(name) {
			return false
		}
		var err error
		if src, err = read(name); err != nil {
			return false
		}
		visit(src)
	}
	return false
}

// isDill reports whether address is Dill's schema: its short name, or the file
// name of the published package's dill.pkl or a local copy.
func isDill(address string) bool {
	name, _, _ := strings.Cut(address, "@")
	return name == "dill:schema" || address[strings.LastIndexAny(address, "/#:")+1:] == "dill.pkl"
}
