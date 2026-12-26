package importer

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

// The recipe is written as `pkl format` leaves it: a test holds every recipe to
// that.

// width is the longest line pkl format leaves in one piece where it can break it.
const width = 100

// line is a member of the recipe: a property, an item of a list or a block.
type line struct {
	head     string // the property or entry it sets; empty for an item
	value    *expr  // nil for a block
	body     []line
	open     bool     // each member of the block is on a line of its own
	comments []string // said above it
}

func set(head string, value expr) line { return line{head: head, value: &value} }
func setString(head, s string) line    { return set(head, quoted(s)) }
func item(value expr) line             { return line{value: &value} }

// short is a block that goes on one line when it fits there.
func short(head string, body ...line) line { return line{head: head, body: body} }

// open is a block with each member on a line of its own.
func open(head string, body ...line) line { return line{head: head, body: body, open: true} }

// list is a block of strings, such as `command { "a"; "b" }`.
func list(head string, values []string) line {
	out := short(head)
	for _, v := range values {
		out.body = append(out.body, item(quoted(v)))
	}
	return out
}

// key is the name of an entry of a mapping.
func key(name string) string { return "[" + pklString(name) + "]" }

// note adds a comment above the line. It is the only place text of the Compose
// file goes into a comment: without control characters, none of it can end the
// line and be read as Pkl.
func (l *line) note(format string, args ...any) {
	l.comments = append(l.comments, strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, fmt.Sprintf(format, args...)))
}

// expr is a Pkl expression: text, a call of a function, or the first of several
// that is not null.
type expr struct {
	text  string
	call  string // the function, or "??"
	args  []expr
	toInt bool
	fails bool // evaluating it can throw, so it must not be an eager argument
}

func atom(text string) expr { return expr{text: text} }
func quoted(s string) expr  { return atom(pklString(s)) }

func call(function string, args ...expr) expr {
	e := expr{call: function, args: args}
	for _, a := range args {
		e.fails = e.fails || a.fails
	}
	return e
}

// coalesce is a ?? b, which evaluates b only when a is null.
func coalesce(a, b expr) expr {
	if b.call == "??" {
		return call("??", append([]expr{a}, b.args...)...)
	}
	return call("??", a, b)
}

// flat is the expression on one line.
func (e expr) flat() string {
	out := e.text
	if e.call != "" {
		args := make([]string, len(e.args))
		for i, a := range e.args {
			args[i] = a.flat()
		}
		if e.call == "??" {
			out = strings.Join(args, " ?? ")
		} else {
			out = e.call + "(" + strings.Join(args, ", ") + ")"
		}
	}
	if e.toInt {
		out += ".toInt()"
	}
	return out
}

// flat is the line in one piece, where it can be.
func (l line) flat() (string, bool) {
	switch {
	case len(l.comments) > 0 || l.open && len(l.body) > 0:
		return "", false
	case l.value != nil && l.head == "":
		return l.value.flat(), true
	case l.value != nil:
		return l.head + " = " + l.value.flat(), true
	case len(l.body) == 0:
		return l.head + " {}", true
	}
	members := make([]string, len(l.body))
	for i, member := range l.body {
		var ok bool
		if members[i], ok = member.flat(); !ok {
			return "", false
		}
	}
	return l.head + " { " + strings.Join(members, "; ") + " }", true
}

type printer struct{ strings.Builder }

func fits(indent int, s string) bool { return indent+len(utf16.Encode([]rune(s))) <= width }

func (p *printer) put(indent int, s string) {
	p.WriteString(strings.Repeat(" ", indent) + s + "\n")
}

func (p *printer) line(indent int, l line) {
	for _, comment := range l.comments {
		p.put(indent, "// "+comment)
	}
	l.comments = nil
	if flat, ok := l.flat(); ok && fits(indent, flat) {
		p.put(indent, flat)
		return
	}
	switch {
	case l.value != nil && l.head == "":
		p.expr(indent, "", *l.value, "")
	case l.value != nil:
		p.put(indent, l.head+" =")
		p.expr(indent+2, "", *l.value, "")
	case len(l.body) == 0:
		p.put(indent, l.head+" {}")
	default:
		p.put(indent, l.head+" {")
		for _, member := range l.body {
			p.line(indent+2, member)
		}
		p.put(indent, "}")
	}
}

// expr writes e between prefix and suffix, broken where it does not fit.
func (p *printer) expr(indent int, prefix string, e expr, suffix string) {
	flat := prefix + e.flat() + suffix
	switch {
	case fits(indent, flat):
		p.put(indent, flat)
	case e.toInt:
		e.toInt = false
		if method, ok := strings.CutPrefix(e.call, "dill."); ok {
			p.put(indent, prefix+"dill")
			e.call = "." + method
			p.expr(indent+2, "", e, "")
		} else {
			p.expr(indent, prefix, e, "")
		}
		p.put(indent+2, ".toInt()"+suffix)
	case e.call == "??":
		p.expr(indent, prefix, e.args[0], "")
		for i, a := range e.args[1:] {
			end := ""
			if i == len(e.args)-2 {
				end = suffix
			}
			p.expr(indent+2, "?? ", a, end)
		}
	case e.call != "":
		p.put(indent, prefix+e.call+"(")
		for _, a := range e.args {
			p.expr(indent+2, "", a, ",")
		}
		p.put(indent, ")"+suffix)
	default:
		p.put(indent, flat)
	}
}

// recipe is what writing one needs to know, and learns for its first lines.
type recipe struct {
	place  bindPlace
	names  map[string]string // of the Compose file's variables, in the recipe
	helped bool              // it calls dill:helpers
	locals []string          // the local functions it calls
	folder bool              // the source of a mount is being written
}

// helper calls a function of dill:helpers for a variable of the Compose file.
func (r *recipe) helper(function, variable string, more ...expr) expr {
	r.helped = true
	if spelled := r.names[variable]; spelled != "" {
		variable = spelled
	}
	return call("dill."+function, append([]expr{quoted(variable)}, more...)...)
}

func (r *recipe) required(variable string) expr {
	e := r.helper("required", variable)
	e.fails = true
	return e
}

// local calls a function the recipe declares itself.
func (r *recipe) local(name string, args ...expr) expr {
	if !slices.Contains(r.locals, name) {
		r.locals = append(r.locals, name)
	}
	return call(name, args...)
}

// value is a Compose string, which may read variables.
func (r *recipe) value(s string) expr {
	parts, err := parseTemplate(s)
	if err != nil {
		// Unreachable: values are validated at parse time. Fail evaluation.
		return atom(`throw("invalid interpolation")`)
	}
	return r.template(parts, false)
}

// template is the text of parts. nested says they are the default or the
// alternative of another variable.
func (r *recipe) template(parts []tmplPart, nested bool) expr {
	if len(parts) == 1 && parts[0].name != "" {
		return r.variable(parts[0], nested)
	}
	var b strings.Builder
	fails := false
	b.WriteByte('"')
	for _, p := range parts {
		if p.name == "" {
			b.WriteString(pklEscape(p.lit))
			continue
		}
		e := r.variable(p, nested)
		fails = fails || e.fails
		b.WriteString(`\(` + e.flat() + `)`)
	}
	b.WriteByte('"')
	return expr{text: b.String(), fails: fails}
}

func (r *recipe) variable(p tmplPart, nested bool) expr {
	switch p.op {
	case "":
		if nested {
			// Compose puts nothing for an unset one, and an argument is
			// evaluated whether it is used or not.
			return r.helper("variable", p.name, quoted(""))
		}
		return r.required(p.name)
	case "?", ":?":
		return r.required(p.name)
	case "-", ":-":
		otherwise := r.template(p.arg, true)
		if otherwise.fails {
			return coalesce(r.helper("optional", p.name), otherwise)
		}
		// An empty value takes the default, as in Compose. That matters where it
		// would name another folder.
		if p.op == ":-" && r.folder {
			return r.local("unlessEmpty", r.helper("optional", p.name), otherwise)
		}
		return r.helper("variable", p.name, otherwise)
	case "+":
		return r.local("whenGiven", r.helper("optional", p.name), r.template(p.arg, true))
	default: // ":+"
		return r.local("whenFilled", r.helper("optional", p.name), r.template(p.arg, true))
	}
}

// number is a Compose string that stands for a whole number.
func (r *recipe) number(s string) expr {
	if !hasVariable(s) {
		if s == "" {
			return atom("0")
		}
		return atom(s)
	}
	parts := mustParse(s)
	if p := parts[0]; len(parts) == 1 && (p.op == "-" || p.op == ":-") && len(p.arg) == 1 && plainNumber(p.arg[0].lit) {
		return r.helper("variable", p.name, atom(p.arg[0].lit))
	}
	e := r.template(parts, false)
	if e.call != "" && !strings.HasPrefix(e.call, "dill.") {
		e = expr{text: `"\(` + e.flat() + `)"`}
	}
	e.toInt = true
	return e
}

// address is the host address of a port. Compose takes an empty one as every
// address, which the recipe writes as none.
func (r *recipe) address(s string) expr {
	if parts := mustParse(s); anyAddress(parts) {
		return r.helper("optional", parts[0].name)
	}
	return r.value(s)
}

// anyAddress is whether a host address is a variable alone that stands for
// every address when it is not set.
func anyAddress(parts []tmplPart) bool {
	return len(parts) == 1 && parts[0].name != "" && len(parts[0].arg) == 0 && (parts[0].op == "" || parts[0].op == "-" || parts[0].op == ":-")
}

// source is the source of a bind mount.
func (r *recipe) source(m mount) expr {
	if !m.variable {
		return quoted(m.source)
	}
	names, _ := variablesOf(m.source, "")
	name := names[0]
	if spelled := r.names[name]; spelled != "" {
		name = spelled
	}
	r.folder = true
	defer func() { r.folder = false }()
	return r.local("folder", quoted(name), r.value(m.source))
}

// declarations are the local functions the recipe calls, as pkl format writes
// them.
func (r *recipe) declarations() []string {
	var out []string
	slices.Sort(r.locals)
	for _, name := range r.locals {
		switch name {
		case "whenGiven":
			out = append(out, `local function whenGiven(value: String?, text: String): String = if (value == null) "" else text`)
		case "whenFilled":
			out = append(out, "local function whenFilled(value: String?, text: String): String =\n"+
				`  if (value == null || value.isEmpty) "" else text`)
		case "unlessEmpty":
			out = append(out, "local function unlessEmpty(value: String?, otherwise: String): String =\n"+
				`  if (value == null || value.isEmpty) otherwise else value`)
		case "folder":
			out = append(out, r.folderFunction()...)
		}
	}
	return out
}

// folderFunction reads the source of a mount from a variable as Compose does:
// doubled and trailing slashes count for nothing, and a relative path is beside
// the Compose file. A bare word is the name of a volume there, which a variable
// cannot choose here.
func (r *recipe) folderFunction() []string {
	branches := "    else if (p.startsWith(\"/\") || p.startsWith(\"./\"))\n      p\n"
	var out []string
	if r.place.running {
		relative := `throw("\(variable) is relative: write the full path, as the Compose folder is not known")`
		if r.place.projectDir != "" {
			var folder printer
			folder.line(0, setString("local composeFolder", r.place.projectDir))
			out = append(out, strings.TrimSuffix(folder.String(), "\n"))
			relative = "composeFolder + p.drop(1)"
		}
		branches = "    else if (p.startsWith(\"/\"))\n      p\n    else if (p.startsWith(\"./\"))\n      " + relative + "\n"
	}
	return append(out, "local function folder(variable: String, path: String): String =\n"+
		`  let (p = path.replaceAll(Regex("/{2,}"), "/").replaceAll(Regex("(?<=.)/$"), ""))`+"\n"+
		`    if (p.split("/").contains(".."))`+"\n"+
		`      throw("The path from \(variable) must not lead through ..")`+"\n"+
		branches+
		"    else\n"+
		`      throw("The path from \(variable) must start with / or ./")`)
}
