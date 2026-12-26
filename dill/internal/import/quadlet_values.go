package importer

import (
	"regexp"
	"strings"
)

// Quadlet writes a value into the unit's command line without escaping % or $,
// so systemd fills in both before Podman sees it. What it would put there is
// written out where the files say it for certain. Otherwise the recipe reads a
// variable, or the value is a problem.

var dollarName = regexp.MustCompile(`^\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// What is asked for where systemd knows a folder and the files do not.
const runtimeVariable = "RUNTIME_FOLDER"

// home is the home folder of whoever runs the unit, when the folder of the file
// says who that is.
func home(u *unitFile) (string, bool) {
	if rootQuadletFolder(u.dir) {
		return "/root", true
	}
	if i := strings.Index(u.dir+"/", "/.config/containers/systemd/"); i > 0 {
		return u.dir[:i], true
	}
	return "", false
}

// rootSpecifiers are those of a unit systemd of the machine runs.
var rootSpecifiers = map[byte]string{'u': "root", 'U': "0", 't': "/run", 'S': "/var/lib", 'C': "/var/cache", 'L': "/var/log", 'E': "/etc"}

type textPart struct{ literal, variable string }

// text is a word of a value as Podman gets it. With template it is written as
// Compose writes text, where $ is $$ and ${V} is a variable. A word that needs a
// variable is written so whether or not the setting can read one.
func (q *quadlet) text(u *unitFile, e unitEntry, word string, template bool) string {
	var parts []textPart
	lit := func(s string) { parts = append(parts, textPart{literal: s}) }
	variable := func(name string) {
		parts = append(parts, textPart{variable: name})
	}
	unknownHome := func() {
		if folder, ok := home(u); ok {
			lit(folder)
			return
		}
		q.once("%h", u.name+": %h and $HOME are the home folder of the user the unit runs as, which these files do not say: set the variable "+homeVariable+" to its full path on the target.")
		variable(homeVariable)
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c == '%' && i+1 < len(word) {
			i++
			spec := word[i]
			value, known := rootSpecifiers[spec]
			switch {
			case spec == '%':
				lit("%")
			case spec == 'n':
				lit(u.serviceUnit())
			case spec == 'N' || spec == 'p':
				lit(strings.TrimSuffix(u.serviceUnit(), ".service"))
			case spec == 'h':
				unknownHome()
			case known && rootQuadletFolder(u.dir):
				lit(value)
			case spec == 't':
				q.once("%t", u.name+": %t is the runtime folder of the user the unit runs as, which these files do not say: set the variable "+runtimeVariable+" to it, such as /run/user/1000.")
				variable(runtimeVariable)
			default:
				q.problem(u, e.line, e.key, "what systemd puts for %"+string(spec)+" is not known from these files", "Write the value out.")
				lit("%" + string(spec))
			}
			continue
		}
		if c != '$' || i+1 == len(word) {
			lit(word[i : i+1])
			continue
		}
		name := ""
		switch m := dollarName.FindStringSubmatch(word[i+1:]); {
		case word[i+1] == '$':
			lit("$")
			i++
			continue
		case m != nil:
			name, i = m[1], i+len(m[0])
		// Without braces only a whole word is filled in.
		case i == 0 && envName.MatchString(word[1:]):
			name, i = word[1:], len(word)
		default:
			lit("$")
			continue
		}
		if value, ok := q.serviceEnv(u)[name]; ok {
			lit(value)
		} else if name == "HOME" {
			unknownHome()
		} else {
			q.once("$"+u.name+" "+name, u.name+": systemd fills in $"+name+" from the unit's environment, which these files do not give: the recipe reads the variable "+name+".")
			variable(name)
		}
	}
	reads := false
	for _, p := range parts {
		reads = reads || p.variable != ""
	}
	var out strings.Builder
	for _, p := range parts {
		switch {
		case p.variable != "":
			out.WriteString("${" + p.variable + "}")
		case template || reads:
			out.WriteString(strings.ReplaceAll(p.literal, "$", "$$"))
		default:
			out.WriteString(p.literal)
		}
	}
	return out.String()
}

// serviceEnv is what Environment in [Service] gives systemd to fill in from.
func (q *quadlet) serviceEnv(u *unitFile) map[string]string {
	out := map[string]string{}
	for _, e := range u.all("Service", "Environment") {
		words, err := execWords(e.value)
		if err != nil {
			continue
		}
		for _, word := range words {
			if name, value, ok := strings.Cut(word, "="); ok {
				out[name] = value
			}
		}
	}
	return out
}

// podmanEnvFile reads a file as podman --env-file does: a value is what follows
// the =, with any quotes.
func podmanEnvFile(text string) (values map[string]string, inherited []string, bad []int) {
	values = map[string]string{}
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimLeft(line, " \t\r")
		if line == "" || line[0] == '#' {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		switch {
		case name == "" || strings.ContainsRune(line, 0) || !ok && strings.HasSuffix(name, "*"):
			bad = append(bad, i+1)
		case !ok:
			inherited = append(inherited, name)
		default:
			values[name] = value
		}
	}
	return values, inherited, bad
}
