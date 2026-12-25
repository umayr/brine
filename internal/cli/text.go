package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// colours are the escape sequences that only colour text.
var colours = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// safe is one line of the server's text for a terminal: nothing in it can move
// the cursor, change the terminal or reorder what is shown.
func safe(s string) string {
	s = strings.TrimSuffix(colours.ReplaceAllString(strings.ToValidUTF8(s, "\uFFFD"), ""), "\r")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\n':
			b.WriteByte(' ')
		case r < 0x20:
			fmt.Fprintf(&b, `\x%02x`, r)
		case unsafeRune(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unsafeRune reports the controls above ASCII, and the marks that end a line or
// reorder text.
func unsafeRune(r rune) bool {
	return r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Bidi_Control, r)
}

// encode is v as JSON that is safe to print to a terminal as well. indent is
// empty for one line.
func encode(v any, indent string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, r := range b.String() {
		if unsafeRune(r) { // only ever inside a string
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.Bytes(), nil
}
