package drafts

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// A recipe can read something else once it is deployed than it did for its
// reviewer. Nothing here tells code from comments and strings, or Pkl from other
// files, since whoever writes the recipe could then hide one as the other: every
// place that has the words is named, unless it is one of the few forms that say
// all of what they do.

var (
	// variableRead is the one form in which a draft is given a variable.
	variableRead = regexp.MustCompile(`\bread\??\("env:(BRINE_VAR_[A-Z0-9_]+)"\)`)
	// fileRead takes a file's content. Without one of these words it is a
	// resource, which has the address of the file in it.
	fileRead = regexp.MustCompile(`^read\??\("([^"\\%\n\r]+)"\)\??\.(?:text|bytes|base64)\b`)
	// plainImport is an address that is written out, or a word in a sentence.
	plainImport = regexp.MustCompile(`^(?:import|amends|extends)[ \t\r\n]+(?:"[^"\\%\n\r]*"|[A-Za-z])`)

	readWord   = regexp.MustCompile(`\bread\b`)
	importWord = regexp.MustCompile(`\b(?:import|amends|extends)\b`)
	placeWord  = regexp.MustCompile(`[uU]ri\b|pkl:reflect|pkl:Project`)
)

// Reads names the variables that files read, each by read("env:BRINE_VAR_NAME")
// or read?("env:BRINE_VAR_NAME") and nothing else.
func Reads(files map[string]string) []string {
	found := map[string]bool{}
	for _, text := range files {
		for _, m := range variableRead.FindAllStringSubmatch(text, -1) {
			found[m[1]] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// The kinds of a Mark.
const (
	// MarkReads has the word read in any other form.
	MarkReads = "reads"
	// MarkImports has an import whose address is not written out.
	MarkImports = "imports"
	// MarkPlace can learn the folder it is evaluated in, and so tell a draft's
	// check from a deploy.
	MarkPlace = "place"
	// MarkScript is a file whose first line Pkl skips.
	MarkScript = "script"
	// MarkFile reads one of the stack's own files, by its name. It is no warning.
	MarkFile = "file"
)

// Mark is a line that a reviewer has to look at.
type Mark struct {
	Kind, File string
	Line       int
	Text       string // the line, or the file it reads
}

// maxMarkText cuts Mark.Text.
const maxMarkText = 160

// Marks are those lines of the named files, by file and line, each kind once a
// line. all are the files as they will be together.
func Marks(all map[string]string, names []string) []Mark {
	found := map[Mark]bool{}
	for _, name := range names {
		text := all[name]
		add := func(kind string, at int, shown string) {
			if shown == "" {
				shown = lineAt(text, at)
			}
			found[Mark{kind, name, 1 + strings.Count(text[:at], "\n"), shown}] = true
		}
		if strings.HasPrefix(strings.TrimPrefix(text, "\ufeff"), "#!") {
			add(MarkScript, 0, "")
		}
		for _, m := range readWord.FindAllStringIndex(text, -1) {
			rest := text[m[0]:]
			if v := variableRead.FindStringIndex(rest); v != nil && v[0] == 0 {
				continue
			}
			if f := fileRead.FindStringSubmatch(rest); f != nil {
				own := path.Join(path.Dir(name), f[1])
				if _, ok := all[own]; ok {
					add(MarkFile, m[0], own)
					continue
				}
			}
			add(MarkReads, m[0], "")
		}
		for _, m := range importWord.FindAllStringIndex(text, -1) {
			if !plainImport.MatchString(text[m[0]:]) {
				add(MarkImports, m[0], "")
			}
		}
		for _, m := range placeWord.FindAllStringIndex(text, -1) {
			add(MarkPlace, m[0], "")
		}
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b Mark) int {
		return cmp.Or(strings.Compare(a.File, b.File), a.Line-b.Line, strings.Compare(a.Kind, b.Kind), strings.Compare(a.Text, b.Text))
	})
}

// lineAt is the line of text around at, cut so that at is in it.
func lineAt(text string, at int) string {
	start := strings.LastIndexByte(text[:at], '\n') + 1
	line, _, _ := strings.Cut(text[start:], "\n")
	cut := ""
	if at-start > maxMarkText/2 {
		line, cut = line[at-start-maxMarkText/4:], "…"
	}
	if len(line) > maxMarkText {
		line = line[:maxMarkText] + "…"
	}
	return cut + strings.TrimSpace(strings.ToValidUTF8(line, ""))
}
