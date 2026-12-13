package importer

import (
	"fmt"
	"strings"
	"unicode"
)

// Compose interpolation is translated to Pkl that reads the evaluation
// environment (read("env:NAME")). The importer never reads an env file or
// resolves a value; the generated module does, at evaluation time.

const maxInterpolationDepth = 4

// tmplPart is a literal run, or a variable reference when name is set.
// op is "", "-", ":-", "?", ":?", "+" or ":+"; arg is the nested word of the
// operators that take one.
type tmplPart struct {
	lit  string
	name string
	op   string
	arg  []tmplPart
}

type tmplParser struct {
	s     string
	pos   int
	depth int
}

// parseTemplate parses a Compose string. Errors never contain input text.
func parseTemplate(s string) ([]tmplPart, error) {
	p := &tmplParser{s: s}
	return p.word(false)
}

func isNameStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
func isNameChar(c byte) bool { return isNameStart(c) || c >= '0' && c <= '9' }

func (p *tmplParser) word(inBrace bool) ([]tmplPart, error) {
	var parts []tmplPart
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, tmplPart{lit: lit.String()})
			lit.Reset()
		}
	}
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		if c == '}' && inBrace {
			p.pos++
			flush()
			return parts, nil
		}
		if c != '$' {
			lit.WriteByte(c)
			p.pos++
			continue
		}
		if p.pos+1 >= len(p.s) {
			return nil, fmt.Errorf("invalid interpolation: lone $ (write $$ for a literal dollar)")
		}
		next := p.s[p.pos+1]
		switch {
		case next == '$':
			lit.WriteByte('$')
			p.pos += 2
		case isNameStart(next):
			p.pos++
			start := p.pos
			for p.pos < len(p.s) && isNameChar(p.s[p.pos]) {
				p.pos++
			}
			flush()
			parts = append(parts, tmplPart{name: p.s[start:p.pos]})
		case next == '{':
			p.pos += 2
			flush()
			part, err := p.braced()
			if err != nil {
				return nil, err
			}
			parts = append(parts, part)
		default:
			return nil, fmt.Errorf("invalid interpolation: $ must be followed by a variable name, { or $")
		}
	}
	if inBrace {
		return nil, fmt.Errorf("invalid interpolation: unterminated ${")
	}
	flush()
	return parts, nil
}

func (p *tmplParser) braced() (tmplPart, error) {
	start := p.pos
	if p.pos >= len(p.s) || !isNameStart(p.s[p.pos]) {
		return tmplPart{}, fmt.Errorf("invalid interpolation: invalid variable name")
	}
	for p.pos < len(p.s) && isNameChar(p.s[p.pos]) {
		p.pos++
	}
	part := tmplPart{name: p.s[start:p.pos]}
	if p.pos >= len(p.s) {
		return part, fmt.Errorf("invalid interpolation: unterminated ${")
	}
	if p.s[p.pos] == '}' {
		p.pos++
		return part, nil
	}
	op := ""
	if p.s[p.pos] == ':' {
		op = ":"
		p.pos++
	}
	if p.pos >= len(p.s) || !strings.ContainsRune("-?+", rune(p.s[p.pos])) {
		return part, fmt.Errorf("invalid interpolation: unsupported ${NAME...} form")
	}
	part.op = op + string(p.s[p.pos])
	p.pos++
	if p.depth >= maxInterpolationDepth {
		return part, fmt.Errorf("invalid interpolation: nested too deeply")
	}
	p.depth++
	arg, err := p.word(true)
	p.depth--
	if err != nil {
		return part, err
	}
	if strings.HasSuffix(part.op, "?") {
		for _, a := range arg {
			if a.name != "" {
				return part, fmt.Errorf("invalid interpolation: error message must be literal text")
			}
		}
	}
	part.arg = arg
	return part, nil
}

func checkTemplate(s string) error {
	_, err := parseTemplate(s)
	return err
}

// sampleValue substitutes a placeholder for every variable so the translated
// value can be checked with Dill's runtime validators. It proves nothing about
// the value that evaluation will produce.
func sampleValue(s string) string {
	parts, err := parseTemplate(s)
	if err != nil {
		return s
	}
	var b strings.Builder
	for _, p := range parts {
		if p.name != "" {
			b.WriteString("x")
		} else {
			b.WriteString(p.lit)
		}
	}
	return b.String()
}

func samples(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = sampleValue(s)
	}
	return out
}

// pklValue renders a Compose string (which may interpolate) as a Pkl expression.
func pklValue(s string) string {
	if !strings.Contains(s, "$") {
		return pklString(s)
	}
	parts, err := parseTemplate(s)
	if err != nil {
		// Unreachable: values are validated at parse time. Fail evaluation.
		return `throw("invalid interpolation")`
	}
	return templateExpr(parts, 0)
}

func templateExpr(parts []tmplPart, level int) string {
	if len(parts) == 0 {
		return `""`
	}
	if len(parts) == 1 && parts[0].name != "" {
		return varExpr(parts[0], level)
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, p := range parts {
		if p.name == "" {
			b.WriteString(pklEscape(p.lit))
			continue
		}
		b.WriteString(`\(` + varExpr(p, level) + `)`)
	}
	b.WriteByte('"')
	return b.String()
}

func varExpr(p tmplPart, level int) string {
	read := fmt.Sprintf(`read?("env:%s")`, p.name)
	v := fmt.Sprintf("v%d", level)
	arg := func() string { return templateExpr(p.arg, level+1) }
	switch p.op {
	case "":
		return fmt.Sprintf(`read("env:%s")`, p.name)
	case "-":
		return fmt.Sprintf(`(%s ?? %s)`, read, arg())
	case ":-":
		return fmt.Sprintf(`(let (%[1]s = %[2]s) if (%[1]s == null || %[1]s.isEmpty) %[3]s else %[1]s)`, v, read, arg())
	case "?":
		return fmt.Sprintf(`(%s ?? throw(%s))`, read, requiredMessage(p))
	case ":?":
		return fmt.Sprintf(`(let (%[1]s = %[2]s) if (%[1]s == null || %[1]s.isEmpty) throw(%[3]s) else %[1]s)`, v, read, requiredMessage(p))
	case "+":
		return fmt.Sprintf(`(if (%s != null) %s else "")`, read, arg())
	default: // ":+"
		return fmt.Sprintf(`(let (%[1]s = %[2]s) if (%[1]s != null && !%[1]s.isEmpty) %[3]s else "")`, v, read, arg())
	}
}

func requiredMessage(p tmplPart) string {
	var msg strings.Builder
	for _, a := range p.arg {
		msg.WriteString(a.lit)
	}
	text := "required variable " + p.name + " is missing a value"
	if msg.Len() > 0 {
		text += ": " + msg.String()
	}
	return pklString(text)
}

func pklEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if unicode.IsControl(r) {
				fmt.Fprintf(&b, `\u{%x}`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}
