package drafts

import (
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
		if store.IsPklFile(name[strings.LastIndex(name, "/")+1:]) {
			s := scanner{text: text, found: found}
			s.code(0, false)
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// scanner walks Pkl just far enough to tell code from comments and strings.
type scanner struct {
	text  string
	found map[string]bool
}

func word(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// code reads from i to the end, or to the parenthesis that closes an
// interpolation, and returns what follows it.
func (s *scanner) code(i int, interpolated bool) int {
	const (
		none = iota
		read // read or read?
		open // read(
		name // read("env:NAME"
	)
	at, variable, depth := none, "", 0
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
			after, isEnv := strings.CutPrefix(literal, "env:")
			if at == open && plain && isEnv && after != "" {
				at, variable = name, after
			} else {
				at = none
			}
		case c == '`':
			end := strings.IndexByte(rest[1:], '`')
			if end < 0 {
				return len(s.text)
			}
			i, at = i+end+2, none
		case word(c):
			start := i
			for i < len(s.text) && word(s.text[i]) {
				i++
			}
			at = none
			if s.text[start:i] == "read" {
				at = read
			}
		case c == '?' && at == read:
			i++
		case c == '(':
			depth++
			i++
			if at == read {
				at = open
			} else {
				at = none
			}
		case c == ')':
			if at == name {
				s.found[variable] = true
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
			at = none
			i++
		}
	}
	return i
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
