package drafts

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/store"
)

// Reads names the environment variables that Pkl files read by a plain name:
// read("env:NAME") and read?("env:NAME"). A name that is put together while the
// recipe is evaluated, or a pattern, is not among them, so nobody is given a
// variable for one.
func Reads(files map[string]string) []string {
	found := map[string]bool{}
	for name, text := range files {
		if isPkl(name) {
			s := scanner{text: text, found: found}
			s.code(0, false)
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func isPkl(name string) bool { return store.IsPklFile(name[strings.LastIndex(name, "/")+1:]) }

// The kinds of an Unclear.
const (
	// WorkedOut reads or imports something whose address is not written out.
	WorkedOut = "worked-out"
	// Reflects imports pkl:reflect, with which a recipe can learn where it is
	// evaluated.
	Reflects = "reflects"
)

// Unclear is a place in a recipe from which reading it does not say what it
// does once deployed.
type Unclear struct {
	Kind, File string
	Text       string // from there to the end of the line
}

// maxUnclearText cuts Unclear.Text.
const maxUnclearText = 120

// Unclears are those places in Pkl files, by file. They tell a reviewer where to
// look; they are no list of everything a recipe could do.
func Unclears(files map[string]string) []Unclear {
	var out []Unclear
	imports := false
	scan := func(pkl bool) {
		for name, text := range files {
			if isPkl(name) == pkl {
				s := scanner{text: text, found: map[string]bool{}, unclear: func(kind string, at int) {
					line, _, _ := strings.Cut(text[at:], "\n")
					line = strings.TrimSpace(line)
					if len(line) > maxUnclearText {
						line = strings.ToValidUTF8(line[:maxUnclearText], "") + "…"
					}
					out = append(out, Unclear{kind, name, line})
				}}
				s.code(0, false)
				imports = imports || s.imports
			}
		}
	}
	scan(true)
	if imports {
		scan(false)
	}
	slices.SortStableFunc(out, func(a, b Unclear) int {
		return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Text, b.Text))
	})
	return out
}

// scanner walks Pkl just far enough to tell code from comments and strings.
type scanner struct {
	text  string
	found map[string]bool
	// unclear is told each place that is, or is nil.
	unclear func(kind string, at int)
	// imports is set when a file is imported that is not named as Pkl.
	imports bool
}

func (s *scanner) note(kind string, at int) {
	if s.unclear != nil {
		s.unclear(kind, at)
	}
}

func word(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// code reads from i to the end, or to the parenthesis that closes an
// interpolation, and returns what follows it.
func (s *scanner) code(i int, interpolated bool) int {
	const (
		none     = iota
		read     // read, read? or read*
		open     // read(
		name     // read("NAME"
		imported // import, amends or extends
	)
	// began is where the word that made at was, and address the string after it.
	at, began, address, pattern, depth := none, 0, "", false, 0
	// other is anything that does not go on with what at says.
	other := func() {
		if at == open || at == name {
			s.note(WorkedOut, began)
		}
		at = none
	}
	for i < len(s.text) {
		rest := s.text[i:]
		switch c := s.text[i]; {
		case strings.HasPrefix(rest, "//"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				return len(s.text)
			}
			i += end
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return len(s.text)
			}
			i += end + 4
		case c == '"' || c == '#' && strings.HasPrefix(strings.TrimLeft(rest, "#"), `"`):
			literal, plain, next := s.str(i)
			i = next
			// Pkl decodes an address, so one with a percent sign is not plain.
			plain = plain && !strings.Contains(literal, "%")
			switch {
			case at == open && plain:
				at, address = name, literal
			case at == imported:
				s.imported(literal, plain, began)
				at = none
			default:
				other()
			}
		case c == '`':
			other()
			end := strings.IndexByte(rest[1:], '`')
			if end < 0 {
				return len(s.text)
			}
			i += end + 2
		case word(c):
			other()
			start := i
			for i < len(s.text) && word(s.text[i]) {
				i++
			}
			began, pattern = start, false
			switch s.text[start:i] {
			case "read":
				at = read
			case "import", "amends", "extends":
				at = imported
			}
		case c == '?' && at == read:
			i++
		case c == '*' && (at == read || at == imported):
			pattern = true
			i++
		case c == '(':
			depth++
			i++
			switch at {
			case read:
				at = open
			case imported:
			default:
				other()
			}
		case c == ')':
			if variable, isEnv := strings.CutPrefix(address, "env:"); at == name && isEnv {
				if pattern {
					s.note(WorkedOut, began)
				} else if variable != "" {
					s.found[variable] = true
				}
			}
			at = none
			i++
			if depth == 0 && interpolated {
				return i
			}
			depth--
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		default:
			other()
			i++
		}
	}
	return i
}

func (s *scanner) imported(address string, plain bool, began int) {
	switch {
	case !plain:
		s.note(WorkedOut, began)
	case strings.HasPrefix(address, "pkl:reflect"):
		s.note(Reflects, began)
	case !strings.Contains(address, ":") && !isPkl(address):
		s.imports = true
	}
}

// str reads the string that starts at i. plain says it holds no escape and no
// interpolation, so that literal is its value.
func (s *scanner) str(i int) (literal string, plain bool, next int) {
	hashes := 0
	for s.text[i] == '#' {
		hashes++
		i++
	}
	pounds := strings.Repeat("#", hashes)
	quote := `"`
	if strings.HasPrefix(s.text[i:], `"""`) {
		quote = `"""`
	}
	i += len(quote)
	start, plain := i, true
	for i < len(s.text) {
		rest := s.text[i:]
		switch {
		case strings.HasPrefix(rest, quote+pounds):
			return s.text[start:i], plain && quote == `"`, i + len(quote) + hashes
		case strings.HasPrefix(rest, `\`+pounds):
			plain = false
			i += 1 + hashes
			if i < len(s.text) && s.text[i] == '(' {
				i = s.code(i+1, true)
			} else {
				i++
			}
		case quote == `"` && rest[0] == '\n':
			// Not a string that Pkl accepts.
			return "", false, i
		default:
			i++
		}
	}
	return "", false, len(s.text)
}
