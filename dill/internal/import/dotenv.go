package importer

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// envLineProblem is what stops one line of an env file. It holds nothing of the
// line.
type envLineProblem struct {
	line    int
	message string
}

var envAssignment = regexp.MustCompile(`^(export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*`)

// parseEnvFile reads an env file as Compose does, for the part of its format
// where that is not in doubt. Anything else is a problem, never a guess: a line
// that would interpolate, an escape or quoting with more than one reading, a
// name without a value. A later line of a name wins, as in Compose.
func parseEnvFile(text string) (map[string]string, []envLineProblem) {
	values := map[string]string{}
	var found []envLineProblem
	line := 1
	bad := func(message string) { found = append(found, envLineProblem{line, message}) }
	if !utf8.ValidString(text) {
		bad("the file is not UTF-8 text")
		return values, found
	}
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
	for _, r := range text {
		switch {
		case r == '\n':
			line++
		case r != ' ' && r != '\t' && (unicode.IsSpace(r) || unicode.IsControl(r)):
			bad("the line holds a control or unusual space character")
			return values, found
		}
	}
	line = 1
	// next drops the rest of the line.
	next := func() {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i:]
		} else {
			text = ""
		}
	}
	for len(found) < MaxProblems {
		for text != "" && (text[0] == ' ' || text[0] == '\t' || text[0] == '\n') {
			if text[0] == '\n' {
				line++
			}
			text = text[1:]
		}
		if text == "" {
			break
		}
		if text[0] == '#' {
			next()
			continue
		}
		m := envAssignment.FindStringSubmatch(text)
		if m == nil || m[1] == "" && m[2] == "export" && !strings.HasPrefix(text, "export=") {
			bad("not a NAME=value line, with a name of letters, digits and _")
			next()
			continue
		}
		name := m[2]
		text = text[len(m[0]):]
		if text == "" || text[0] != '\'' && text[0] != '"' {
			value, _, _ := strings.Cut(text, "\n")
			value, _, _ = strings.Cut(value, " #")
			value = strings.TrimRight(value, " \t")
			switch {
			case strings.HasPrefix(value, "#") || strings.Contains(value, "\t#"):
				bad("a # here may or may not start a comment: quote the value")
			case strings.Contains(value, "$"):
				bad("Compose reads a variable at the $: write the value out, in single quotes")
			default:
				values[name] = value
			}
			next()
			continue
		}
		value, rest, message := quotedValue(text)
		if rest != "" || message == "" {
			// Compose keeps a file's own line endings inside quotes, which what is
			// pasted no longer has.
			if lines := strings.Count(text[:len(text)-len(rest)], "\n"); lines > 0 {
				bad("a quoted value over several lines is not read: write it on one line")
				line += lines
				text = rest
				next()
				continue
			}
		}
		if message != "" {
			bad(message)
			if rest == "" {
				break
			}
			text = rest
			next()
			continue
		}
		text = rest
		after, _, _ := strings.Cut(text, "\n")
		if after = strings.TrimLeft(after, " \t"); after != "" && after[0] != '#' {
			bad("text follows the closing quote")
		} else {
			values[name] = value
		}
		next()
	}
	return values, found
}

// quotedValue reads a value that starts with a quote, and returns what follows
// its closing quote. A rest of "" with a message means the file cannot be read
// further.
func quotedValue(text string) (value, rest, message string) {
	quote := text[0]
	if quote == '\'' {
		end := strings.IndexByte(text[1:], '\'')
		if end < 0 {
			return "", "", "a quote is not closed"
		}
		value, rest = text[1:1+end], text[2+end:]
		if strings.Contains(value, `\`) {
			return "", rest, `Compose reads a \ in single quotes its own way: leave the value unquoted`
		}
		return value, rest, ""
	}
	var out strings.Builder
	for i := 1; i < len(text); i++ {
		switch c := text[i]; c {
		case '"':
			return out.String(), text[i+1:], message
		case '$':
			message = "Compose reads a variable at the $: write the value out, in single quotes"
		case '\\':
			i++
			escaped := byte(0)
			if i < len(text) {
				escaped = map[byte]byte{'\\': '\\', '"': '"', 'n': '\n', 'r': '\r', 't': '\t'}[text[i]]
			}
			if escaped == 0 {
				message = `only \\, \", \n, \r and \t are read in double quotes`
			}
			out.WriteByte(escaped)
		default:
			out.WriteByte(c)
		}
	}
	return "", "", "a quote is not closed"
}
