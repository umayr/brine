package importer

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/containers/podman/v5/pkg/systemd/parser"
)

// MaxQuadletFiles bounds the files of one set. Their text together is bounded by
// MaxInputBytes, as a Compose file is.
const MaxQuadletFiles = 100

// QuadletFile is one file of a set. Name is its file name, or its full path on
// the host, which says where it is.
type QuadletFile struct{ Name, Text string }

var (
	sectionLine = regexp.MustCompile(`^\[(Unit|Container|Pod|Volume|Network|Kube|Build|Image|Artifact|Service|Install|Quadlet|Timer)\][ \t]*$`)
	// headLine is what `head` and `tail -n +1` write above each file.
	headLine = regexp.MustCompile(`^==> (.+) <==$`)
	// unitKey is a key in capitals and small letters, as a unit's are and the
	// environment's names rarely are.
	unitKey = regexp.MustCompile(`^([A-Z]+[a-z0-9]+)+[A-Z]*[ \t]*=`)
	// nameLine is a comment that is only a file's name.
	nameLine = regexp.MustCompile(`^# ?([^\s=\[\]]+\.(container|pod|volume|network|kube|build|image|artifact|timer|conf|env))$`)
)

// IsQuadlet reports whether text is one or more Quadlet files and not Compose:
// its first line that is not blank or a comment opens a section, or names a file.
func IsQuadlet(text string) bool {
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		return sectionLine.MatchString(line) || headLine.MatchString(line)
	}
	return false
}

// SplitQuadlet takes apart text that holds several files, each under a line
// with its name: "# app.container" or "==> app.container <==". Text without
// such a line is one file without a name.
func SplitQuadlet(text string) []QuadletFile {
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n"), "\n")
	// A comment that names a unit starts its file only where a file starts:
	// with a section next. One inside a file is a comment.
	opens := func(rest []string) bool {
		for _, line := range rest {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == ';' || line[0] == '#' && !nameLine.MatchString(line) {
				continue
			}
			return sectionLine.MatchString(line)
		}
		return false
	}
	// A comment that names a file without sections starts one unless what
	// follows belongs to a unit: a section, or a key written as Quadlet's are.
	within := func(rest []string) bool {
		for _, line := range rest {
			line = strings.TrimSpace(line)
			if nameLine.MatchString(line) || headLine.MatchString(line) {
				return false
			}
			if line != "" && line[0] != '#' && line[0] != ';' {
				return sectionLine.MatchString(line) || unitKey.MatchString(line)
			}
		}
		return false
	}
	var files []QuadletFile
	var name string
	var held []string
	flush := func() {
		content := strings.Join(held, "\n")
		if name != "" || strings.TrimSpace(content) != "" && IsQuadlet(content) {
			files = append(files, QuadletFile{Name: name, Text: content})
		}
		held = nil
	}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		next := ""
		if m := headLine.FindStringSubmatch(trimmed); m != nil {
			next = m[1]
		} else if m := nameLine.FindStringSubmatch(trimmed); m != nil {
			if m[2] == "env" && !within(lines[i+1:]) || m[2] != "env" && opens(lines[i+1:]) {
				next = m[1]
			}
		}
		if next == "" {
			held = append(held, line)
			continue
		}
		flush()
		name = next
	}
	flush()
	return files
}

type unitEntry struct {
	line       int
	key, value string
}

// unitFile is one parsed file.
type unitFile struct {
	name     string // the file name
	base     string // without its extension
	kind     string // the extension
	dir      string // the folder it is in on the host, or ""
	sections map[string][]unitEntry
}

// parseUnit reads a unit file as Podman's Quadlet does, keeping the lines. It
// gives the number of the first line it cannot read, or 0.
func parseUnit(text string) (map[string][]unitEntry, int) {
	sections := map[string][]unitEntry{}
	section := ""
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	held, start := "", 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		comment := line == "" || line[0] == '#' || line[0] == ';'
		if comment {
			continue
		}
		if start == 0 {
			start = i + 1
		}
		if cut, continued := strings.CutSuffix(line, `\`); continued {
			line = cut
			if i != len(lines)-1 {
				held += line
				continue
			}
		}
		line, held = held+line, ""
		at := start
		start = 0
		if line == "" {
			continue
		}
		if end := strings.IndexByte(line, ']'); line[0] == '[' && end > 1 && strings.TrimSpace(line[end+1:]) == "" {
			section = line[1:end]
			if _, ok := sections[section]; !ok {
				sections[section] = nil
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimRightFunc(key, unicode.IsSpace)
		if !ok || key == "" || section == "" {
			return nil, at
		}
		sections[section] = append(sections[section], unitEntry{at, key, strings.TrimLeftFunc(value, unicode.IsSpace)})
	}
	return sections, 0
}

// all gives every entry of a key that has a value. An empty one clears those
// before it, as in systemd.
func (u *unitFile) all(section, key string) []unitEntry {
	var out []unitEntry
	for _, e := range u.sections[section] {
		switch {
		case e.key != key:
		case e.value == "":
			out = nil
		default:
			out = append(out, e)
		}
	}
	return out
}

// last is the value of a key that takes one: the last, without the quotes
// around it.
func (u *unitFile) last(section, key string) (unitEntry, bool) {
	for _, e := range slices.Backward(u.sections[section]) {
		if e.key != key {
			continue
		}
		v := strings.TrimRightFunc(e.value, unicode.IsSpace)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		e.value = v
		return e, v != ""
	}
	return unitEntry{}, false
}

func (u *unitFile) value(section, key string) string {
	e, _ := u.last(section, key)
	return e.value
}

func (u *unitFile) yes(section, key string) bool {
	v := strings.ToLower(u.value(section, key))
	return v == "1" || v == "yes" || v == "true" || v == "on"
}

// The splitting of a value is Podman's own.
func asEntry(value string) *parser.UnitFile {
	u := parser.NewUnitFile()
	u.Add("s", "k", value)
	return u
}

// execWords splits as a command line: quotes and C escapes.
func execWords(value string) ([]string, error) {
	words, _, err := asEntry(value).LookupLastArgs("s", "k")
	return words, err
}

// listWords splits a list such as AddCapability, keeping backslashes.
func listWords(value string) []string { return asEntry(value).LookupAllStrv("s", "k") }

// serviceUnit is the name of the systemd unit Quadlet makes of the file.
func (u *unitFile) serviceUnit() string {
	section := map[string]string{"container": "Container", "pod": "Pod", "volume": "Volume", "network": "Network", "kube": "Kube", "build": "Build", "image": "Image", "artifact": "Artifact"}[u.kind]
	if name := u.value(section, "ServiceName"); name != "" {
		return name + ".service"
	}
	if u.kind == "container" || u.kind == "kube" {
		return u.base + ".service"
	}
	return u.base + "-" + u.kind + ".service"
}

// resource is the engine's name for what a volume, network or pod file makes.
func (u *unitFile) resource() string {
	section, key := "Volume", "VolumeName"
	switch u.kind {
	case "network":
		section, key = "Network", "NetworkName"
	case "pod":
		section, key = "Pod", "PodName"
	case "container":
		section, key = "Container", "ContainerName"
	}
	if name := u.value(section, key); name != "" {
		return name
	}
	return "systemd-" + u.base
}

func newUnitFile(file QuadletFile, folder string) *unitFile {
	u := &unitFile{name: path.Base(file.Name), dir: folder}
	if path.IsAbs(file.Name) {
		u.dir = path.Dir(path.Clean(file.Name))
	}
	ext := path.Ext(u.name)
	u.base, u.kind = strings.TrimSuffix(u.name, ext), strings.TrimPrefix(ext, ".")
	return u
}
