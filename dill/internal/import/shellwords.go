package importer

import (
	"errors"
	"strings"
)

// splitShellCommand splits a Compose shell-form command into argv words the way
// Compose does (shell-words semantics, no shell). Each word is returned in
// template form: Compose interpolation is kept for rendering and a literal "$"
// is written "$$". Interpolation is accepted only inside quotes, because
// Compose interpolates before it splits, so an unquoted value containing spaces
// would become several arguments. Errors never contain input text.
func splitShellCommand(s string) ([]string, error) {
	var (
		words  []string
		word   strings.Builder
		inWord bool
		quote  byte // 0, '\'' or '"'
		lit    = func(c byte) {
			word.WriteByte(c)
			if c == '$' {
				word.WriteByte('$')
			}
		}
	)
	flush := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			next := byte(0)
			if i+1 < len(s) {
				next = s[i+1]
			}
			switch {
			case next == '$':
				lit('$')
				inWord = true
				i++
			case isNameStart(next) || next == '{':
				if quote == 0 {
					return nil, errors.New("interpolation in a shell-form command must be inside quotes; use the list form or quote the value")
				}
				end, err := interpolationEnd(s, i)
				if err != nil {
					return nil, err
				}
				word.WriteString(s[i:end])
				inWord = true
				i = end - 1
			default:
				lit('$')
				inWord = true
			}
			continue
		}
		switch quote {
		case '\'':
			if c == '\'' {
				quote = 0
			} else {
				lit(c)
			}
		case '"':
			switch {
			case c == '"':
				quote = 0
			case c == '\\' && i+1 < len(s) && s[i+1] == '$':
				// Compose interpolates before splitting, so \$NAME would still expand.
				if i+2 < len(s) && (isNameStart(s[i+2]) || s[i+2] == '{' || s[i+2] == '$') {
					return nil, errors.New("an escaped $ before a name is ambiguous in a shell-form command; use the list form")
				}
				i++
				lit('$')
			case c == '\\' && i+1 < len(s):
				i++
				lit(unescape(s[i]))
			default:
				lit(c)
			}
		default:
			switch {
			case c == ' ' || c == '\t' || c == '\n' || c == '\r':
				flush()
			case c == '\'' || c == '"':
				quote = c
				inWord = true
			case c == '\\':
				if i+1 >= len(s) {
					return nil, errors.New("shell-form command ends with a backslash; use the list form")
				}
				i++
				if s[i] == '$' && i+1 < len(s) && (isNameStart(s[i+1]) || s[i+1] == '{' || s[i+1] == '$') {
					return nil, errors.New("an escaped $ before a name is ambiguous in a shell-form command; use the list form")
				}
				lit(unescape(s[i]))
				inWord = true
			case strings.IndexByte(";&|<>()`", c) >= 0:
				return nil, errors.New("shell-form command contains a shell operator; Compose does not run a shell here, so use the list form")
			default:
				lit(c)
				inWord = true
			}
		}
	}
	if quote != 0 {
		return nil, errors.New("shell-form command has an unbalanced quote; use the list form")
	}
	flush()
	if len(words) == 0 {
		return nil, errors.New("command must not be empty")
	}
	return words, nil
}

// unescape is the character a backslash escape stands for outside single
// quotes. Compose's splitter turns \n and \t into a newline and a tab and keeps
// every other escaped character as it is.
func unescape(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	}
	return c
}

// interpolationEnd returns the index just past the $NAME or ${...} reference at s[start].
func interpolationEnd(s string, start int) (int, error) {
	i := start + 1
	if s[i] != '{' {
		for i < len(s) && isNameChar(s[i]) {
			i++
		}
		return i, nil
	}
	depth := 0
	for ; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, errors.New("invalid interpolation: unterminated ${")
}
