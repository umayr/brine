package importer

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// bindPlace says how the source of a bind mount is translated.
type bindPlace struct {
	// running reports a stack that already runs: what Compose kept beside its
	// file stays there, in projectDir.
	running    bool
	projectDir string
}

// splitOutsideBraces splits s at sep, except inside ${...}.
func splitOutsideBraces(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			depth++
			i++
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '$':
			i++
		case s[i] == '}' && depth > 0:
			depth--
		case s[i] == sep && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// variablesOf lists the variables of a template, and reports whether any of
// their default or alternative texts holds one of the characters.
func variablesOf(s, characters string) (names []string, holds bool) {
	parts, _ := parseTemplate(s)
	var walk func([]tmplPart, bool)
	walk = func(parts []tmplPart, argument bool) {
		for _, p := range parts {
			switch {
			case p.name != "":
				names = append(names, p.name)
				if !strings.HasSuffix(p.op, "?") {
					walk(p.arg, true)
				}
			case argument && strings.ContainsAny(p.lit, characters):
				holds = true
			}
		}
	}
	walk(parts, false)
	return names, holds
}

func hasVariable(s string) bool {
	names, _ := variablesOf(s, "")
	return len(names) > 0
}

// isBindSource reports whether a short-form mount's source is a path, or may
// become one, rather than the name of a volume.
func isBindSource(source string) bool {
	return path.IsAbs(source) || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~") || strings.Contains(source, "$")
}

// bindSource translates the source of a bind mount. It returns the path or
// template to write, and whether it is a variable path, which the recipe checks
// when it is evaluated.
func (p bindPlace) bindSource(at *yaml.Node, source string) (mount, error) {
	bad := func(message string) (mount, error) { return mount{}, problem(at, message) }
	if err := checkTemplate(source); err != nil {
		return bad("mount source: " + strings.TrimPrefix(err.Error(), "invalid interpolation: "))
	}
	if strings.ContainsFunc(source, unicode.IsControl) {
		return bad("bind paths cannot hold control characters")
	}
	if strings.HasPrefix(source, "~") {
		return bad("bind paths cannot start with ~")
	}
	parts, _ := parseTemplate(source)
	if hasVariable(source) {
		first := parts[0]
		switch {
		case first.name != "":
			return mount{source: source, variable: true}, nil
		case !path.IsAbs(first.lit) && !strings.HasPrefix(first.lit, "./") && !strings.HasPrefix(first.lit, "../"):
			return bad("a mount source with a variable must start with /, ./ or the variable")
		case !path.IsAbs(first.lit) && p.running && p.projectDir == "":
			return bad(needsFolder)
		}
		return mount{source: source, variable: true}, nil
	}
	// A $$ is a literal $.
	var literal strings.Builder
	for _, part := range parts {
		literal.WriteString(part.lit)
	}
	s := literal.String()
	if path.IsAbs(s) {
		s = trimTrailingSlashes(s)
		if path.Clean(s) != s {
			return bad("bind paths must be canonical absolute paths")
		}
		return mount{source: s}, nil
	}
	if s != "." && s != ".." && !strings.HasPrefix(s, "./") && !strings.HasPrefix(s, "../") {
		return bad("bind paths must start with /, ./ or ../")
	}
	relative := path.Clean(s)
	outside := relative == ".." || strings.HasPrefix(relative, "../")
	if p.running {
		if p.projectDir == "" {
			return bad(needsFolder)
		}
		resolved := path.Join(p.projectDir, relative)
		note := fmt.Sprintf("%s is beside the old Compose file, and is written as %s.", source, resolved)
		if outside {
			note = fmt.Sprintf("%s leads outside the Compose folder, and is written as %s.", source, resolved)
		}
		return mount{source: resolved, note: note}, nil
	}
	switch {
	case outside:
		return bad("the path leads outside the stack's folder")
	case relative == ".":
		return bad("the path is the whole stack folder, which holds the recipe")
	}
	return mount{source: "./" + relative, relative: true}, nil
}

const needsFolder = "a relative path of a running stack needs the folder its Compose file is in"

// sourcePkl renders a mount source.
func (p bindPlace) sourcePkl(m mount) string {
	if !m.variable {
		return pklString(m.source)
	}
	names, _ := variablesOf(m.source, "")
	name := names[0]
	// A relative value means a folder beside the Compose file.
	relative := `p0`
	switch {
	case p.running && p.projectDir == "":
		relative = `throw(` + pklString(name+" is a relative path: write the full path, as the stack's Compose folder is not known") + `)`
	case p.running:
		relative = pklString(p.projectDir) + ` + p0.drop(1)`
	}
	// Compose ignores doubled and trailing slashes; a bare word is a volume name,
	// which a variable cannot choose here.
	return `(let (p0 = ` + templateExpr(mustParse(m.source), 0) + `.replaceAll(Regex("/{2,}"), "/").replaceAll(Regex("(?<=.)/$"), "")) ` +
		`if (p0.split("/").any((part) -> part == "..")) throw(` + pklString(name+" must not lead through ..") + `) ` +
		`else if (p0.startsWith("/")) p0 ` +
		`else if (p0.startsWith("./")) ` + relative +
		` else throw(` + pklString(name+" must be a path that starts with / or ./") + `))`
}

func mustParse(s string) []tmplPart {
	parts, _ := parseTemplate(s)
	return parts
}

var digits = regexp.MustCompile(`^[0-9]{1,5}$`)

// portSpec is a Compose short port, [host_ip:]published:target[/protocol],
// whose numbers and address may read variables.
type portSpec struct{ host, published, target, protocol string }

func parsePort(value string) (portSpec, bool) {
	var p portSpec
	parts := splitOutsideBraces(value, '/')
	if len(parts) > 2 {
		return p, false
	}
	p.protocol = "tcp"
	if len(parts) == 2 {
		p.protocol = parts[1]
	}
	parts = splitOutsideBraces(parts[0], ':')
	if len(parts) == 3 {
		p.host, parts = parts[0], parts[1:]
	}
	if len(parts) != 2 || checkTemplate(value) != nil {
		return p, false
	}
	p.published, p.target = parts[0], parts[1]
	// A default that holds a separator would change how Compose splits the port.
	if _, splits := variablesOf(value, "/"); splits || p.protocol != "tcp" && p.protocol != "udp" {
		return p, false
	}
	for _, number := range []string{p.published, p.target} {
		if _, splits := variablesOf(number, ":"); splits || !hasVariable(number) && !digits.MatchString(number) {
			return p, false
		}
	}
	if _, splits := variablesOf(p.host, ":"); splits {
		return p, false
	}
	return p, true
}

func (p portSpec) variable() bool {
	return slices.ContainsFunc([]string{p.host, p.published, p.target}, hasVariable)
}

func portNumberPkl(s string) string {
	names, _ := variablesOf(s, "")
	if len(names) == 0 {
		return strings.TrimLeft(s, "0")
	}
	return `(let (p0 = ` + templateExpr(mustParse(s), 0) + `) if (p0.matches(Regex(#"[0-9]{1,5}"#))) p0.toInt() ` +
		`else throw(` + pklString("the port from "+names[0]+" must be a number") + `))`
}

func (p portSpec) render(b *strings.Builder) {
	fmt.Fprintf(b, "        new Port { target = %s; published = %s", portNumberPkl(p.target), portNumberPkl(p.published))
	switch {
	case hasVariable(p.host):
		// Compose takes an empty address as every address.
		fmt.Fprintf(b, `; hostIp = (let (h0 = %s) if (h0.isEmpty) null else h0)`, templateExpr(mustParse(p.host), 0))
	case p.host != "":
		fmt.Fprintf(b, "; hostIp = %s", pklString(p.host))
	}
	if p.protocol != "tcp" {
		fmt.Fprintf(b, "; protocol = %s", pklString(p.protocol))
	}
	b.WriteString(" }\n")
}
