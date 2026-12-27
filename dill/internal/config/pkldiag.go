package config

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Diagnostic locates one evaluator problem inside the configuration directory.
// Column is reserved and never set today: Pkl trims the excerpt indentation,
// so the caret offset is not a source column. It is best effort: absence
// proves nothing.
type Diagnostic struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
}

const (
	maxDiagnostics       = 32
	maxDiagnosticMessage = 300
	pklErrorHeader       = "–– Pkl Error ––"
)

var (
	// A "/" opening a token (line start, space, quote, backtick or parenthesis)
	// and followed by a non-space is treated as an absolute path.
	absolutePathRE = regexp.MustCompile("(^|[ `'\"(])/[^ ]")
	pklFrameRE     = regexp.MustCompile(`^at .* \((file://\S+), line ([0-9]+)\)$`)
)

// ParsePklDiagnostics extracts source locations from the text report of the
// pinned Pkl version (0.31.x). Frames are returned innermost first, limited to
// files under dir. Text that does not match the expected layout yields nil;
// nothing is guessed. The values are left out of the messages, before those are
// cut to length.
func ParsePklDiagnostics(stderr []byte, dir string, values ...string) []Diagnostic {
	text := strings.ReplaceAll(string(stderr), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	start := -1
	for i, l := range lines {
		if l == pklErrorHeader {
			start = i
			break
		}
	}
	if start < 0 || start+1 >= len(lines) {
		return nil
	}
	roots := diagnosticRoots(dir)
	if len(roots) == 0 {
		return nil
	}
	body := lines[start+1:]
	summary := ""
	if strings.TrimSpace(body[0]) != "" {
		summary = Redact(body[0], values)
	}
	summary = diagnosticMessage(summary, roots)
	if summary == "" {
		return nil
	}

	var out []Diagnostic
	seen := map[string]bool{}
	for _, l := range body {
		m := pklFrameRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		line, err := strconv.Atoi(m[2])
		if err != nil || line < 1 {
			continue
		}
		rel, ok := relativeProjectFile(m[1], roots)
		if !ok {
			continue
		}
		key := rel + ":" + strconv.Itoa(line)
		if seen[key] {
			continue
		}
		seen[key] = true
		msg := summary
		if len(out) > 0 {
			msg = diagnosticMessage("referenced from here: "+summary, roots)
		}
		out = append(out, Diagnostic{File: rel, Line: line, Message: msg})
		if len(out) == maxDiagnostics {
			break
		}
	}
	return out
}

// withoutDrawing is a report without the picture Pkl draws of a constraint that
// failed. It shows what each part of the expression came to, which can be a
// value in another form.
func withoutDrawing(report string) string {
	lines := strings.Split(report, "\n")
	var out []string
	for i := 0; i < len(lines); {
		end := i
		drawn := false
		for end < len(lines) && strings.HasPrefix(lines[end], "    ") {
			drawn = drawn || strings.Contains(lines[end], "│")
			end++
		}
		if !drawn {
			end = max(end, i+1)
			out = append(out, lines[i:end]...)
		} else if end < len(lines) && lines[end] == "" {
			end++ // the empty line after it
		}
		i = end
	}
	return strings.Join(out, "\n")
}

// constraints are Pkl's words for the commonest rules of the schema, and ours.
var constraints = []struct {
	source *regexp.Regexp
	words  string
}{
	{regexp.MustCompile(`^isBetween\((\S+), (\S+)\)$`), "must be from $1 to $2"},
	{regexp.MustCompile(`^this >= (\S+)$`), "must be at least $1"},
	{regexp.MustCompile(`^!is(Empty|Blank)$`), "must not be empty"},
	{regexp.MustCompile(`^isDistinct$`), "has the same entry twice"},
	{regexp.MustCompile(`^isDistinctBy\(\(\w\) -> \w\.(\w+)\)$`), "has two entries with the same $1"},
	{regexp.MustCompile(`^startsWith\("/"\)$`), "must be a full path, which starts with a slash"},
	{regexp.MustCompile(`^this == "/" \|\| !endsWith\("/"\)$`), "must not end with a slash"},
	{regexp.MustCompile(`^!contains\("//"\)$`), "must not have two slashes in a row"},
	{regexp.MustCompile(`^!split\("/"\)\.contains\("(\.+)"\)$`), "must not have $1 as a part of the path"},
	{regexp.MustCompile(`^matches\(Regex\(#"\[A-Za-z0-9\]\[A-Za-z0-9_\.-\][*+]"#\)\)$`), "may only have letters, digits, _, . and -, and starts with a letter or digit"},
	{regexp.MustCompile(`^matches\(Regex\(#"\[a-z\]\[a-z0-9-\]\{0,62\}"#\)\)$`), "may only have lowercase letters, digits and -, starts with a lowercase letter, and has at most 63 characters"},
	{regexp.MustCompile(`^matches\(Regex\(#"\[a-z0-9\]\[a-z0-9-\]\{0,62\}"#\)\)$`), "may only have lowercase letters, digits and -, starts with a lowercase letter or digit, and has at most 63 characters"},
	{regexp.MustCompile(`^(\w+) == null$`), "cannot be used together with $1"},
	{regexp.MustCompile(`^(\w+) != null$`), "needs $1 to be set"},
	{regexp.MustCompile(`^(\w+) == ("[^"]+")$`), "needs $1 = $2"},
	{regexp.MustCompile(`^network != ("[^"]+")$`), "cannot be used with network = $1"},
	{regexp.MustCompile(`^!\(network is ServiceNetwork\)$`), "cannot be used with the network of another service"},
	{regexp.MustCompile(`^\(network != "host" && .*startsWith\("net\."\).*$`), `cannot have net.* with network = "host" or the network of another service`},
	{regexp.MustCompile(`^this != "default"$`), `cannot be "default", which is the stack's own network`},
	{regexp.MustCompile(`^fixedAddressesFit\(.*\)$`), "have a fixed address that is used twice, is the gateway, or is not in its network's subnet"},
}

var (
	violatedRE = regexp.MustCompile("(?m)^( *)Type constraint `(.*)` violated\\.$")
	propertyRE = regexp.MustCompile(`(?m)^at [\w.-]+#(?:.*\.)?(\w+)(?:\[[^\n]*\])? \(`)
	// A frame of Pkl's own modules, or of Dill's schema and helpers, with the lines it shows.
	ownFrameRE = regexp.MustCompile(`(?m)(^.+\n)*^at (pkl\.|.*\((project)?package://pkg\.ushd\.ca/dill@).*\n*`)
	importRE   = regexp.MustCompile("(?mi)^(?:Refusing to load module|No module loader is registered for module) `(?:https?|(?:project)?package):.*$")
	readRE     = regexp.MustCompile("(?mi)^Refusing to read resource `(?:https?|(?:project)?package):.*$")
	fileRE     = regexp.MustCompile("(?m)^Refusing to read resource `file:[^`]*` because it does not match any entry.*$")
)

// What a recipe that asks for the network, or for a file of its repository that
// is not Pkl, is told in place of Pkl's own words.
const (
	importRefused = "A recipe is read without the network: copy this file into the stack's folder, or into its Git repository, and import it from there."
	readRefused   = "A recipe is read without the network: copy this file into the stack's folder and read it from there."
	fileRefused   = "From outside the stack's folder a recipe can only import .pkl files of its Git repository: copy this file into the folder and read it from there."
)

// plainReport is a report without what only somebody who works on Pkl or on the
// schema can use, so that it points at the recipe, and with the commonest
// constraints in words.
func plainReport(report string) string {
	// The one frame of an analysis that names the recipe looks like Pkl's own.
	report = strings.ReplaceAll(report, "at pkl.analyze#importGraph (", "at import (")
	report = ownFrameRE.ReplaceAllString(withoutDrawing(report), "")
	report = importRE.ReplaceAllString(report, importRefused)
	report = fileRE.ReplaceAllString(readRE.ReplaceAllString(report, readRefused), fileRefused)
	property := propertyRE.FindStringSubmatch(report)
	if property == nil {
		return report
	}
	subject := property[1]
	if strings.HasSuffix(property[0], "] (") {
		subject = "an entry of " + subject
	}
	return violatedRE.ReplaceAllStringFunc(report, func(line string) string {
		m := violatedRE.FindStringSubmatch(line)
		for _, c := range constraints {
			if c.source.MatchString(m[2]) {
				return m[1] + subject + " " + c.source.ReplaceAllString(m[2], c.words) + "."
			}
		}
		return line
	})
}

func diagnosticRoots(dir string) []string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil
	}
	roots := []string{filepath.Clean(abs)}
	if real, err := filepath.EvalSymlinks(abs); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	return roots
}

func relativeProjectFile(uri string, roots []string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.Path == "" {
		return "", false
	}
	p := filepath.Clean(u.Path)
	for _, root := range roots {
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return filepath.ToSlash(rel), true
	}
	return "", false
}

// diagnosticMessage returns a single printable line with project paths made
// relative, or "" when it would still expose a path or package internals.
func diagnosticMessage(s string, roots []string) string {
	s = strings.TrimSpace(s)
	for _, r := range roots {
		escaped := (&url.URL{Path: r}).EscapedPath()
		for _, v := range []string{"file://" + escaped + "/", "file://" + r + "/", escaped + "/", r + "/"} {
			s = strings.ReplaceAll(s, v, "")
		}
	}
	home, _ := os.UserHomeDir()
	if strings.Contains(s, "file:") || strings.Contains(s, "package:") || strings.Contains(s, "projectpackage:") ||
		(home != "" && home != "/" && strings.Contains(s, home)) {
		return ""
	}
	if absolutePathRE.MatchString(s) {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxDiagnosticMessage {
		s = s[:maxDiagnosticMessage]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strings.TrimSpace(s)
}
