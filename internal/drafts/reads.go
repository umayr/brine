package drafts

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/pkl"
)

// A recipe can read something else once it is deployed than it did for its
// reviewer. Nothing here tells code from comments and strings, or Pkl from other
// files, since whoever writes the recipe could then hide one as the other: every
// place that has the words is named, unless it is one of the few forms that say
// all of what they do.

var (
	// fileRead takes a file's content. Without one of these words it is a
	// resource, which has the address of the file in it.
	fileRead = regexp.MustCompile(`^read\??\("([^"\\%\n\r]+)"\)\??\.(?:text|bytes|base64)\b`)
	// plainImport is an address that is written out, or a word in a sentence.
	plainImport = regexp.MustCompile(`^(?:import|amends|extends)[ \t\r\n]+(?:"[^"\\%\n\r]*"|[A-Za-z])`)

	readWord   = regexp.MustCompile(`\bread\b`)
	importWord = regexp.MustCompile(`\b(?:import|amends|extends)\b`)
	placeWord  = regexp.MustCompile(`[uU]ri\b|pkl:reflect|pkl:Project`)

	// A reviewer takes dill.variable("PORT", 8080) for a call of Dill's helpers,
	// so dill may be no name for anything else.
	dillWord      = regexp.MustCompile(`\bdill\b`)
	helpersImport = regexp.MustCompile(`\bimport[ \t\r\n]+"dill:helpers"[ \t\r\n]+as[ \t\r\n]+(dill)\b`)
	// dillImport is an address that gives its import the name dill, unless as
	// gives it another.
	dillImport = regexp.MustCompile(`^import[ \t\r\n]+"(?:[^"\n\r]*[/:#])?dill(?:\.[^"/\n\r]*)?"`)
	asName     = regexp.MustCompile(`^[ \t\r\n]+as[ \t\r\n]`)
)

// Reads names the variables that files read by their names, as pkl.Variables
// finds them, each as it is in the environment.
func Reads(files map[string]string) []string {
	found := map[string]bool{}
	for _, text := range files {
		names, _ := pkl.Variables(text)
		for _, name := range names {
			found[pkl.VariablePrefix+name] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// The kinds of a Mark.
const (
	// MarkReads has the word read, variable, required or optional in a form
	// that does not say which variable or file it reads.
	MarkReads = "reads"
	// MarkImports has an import whose address is not written out.
	MarkImports = "imports"
	// MarkPlace can learn the folder it is evaluated in, and so tell a draft's
	// check from a deploy.
	MarkPlace = "place"
	// MarkName has the name dill where it may stand for something else than
	// Dill's helpers.
	MarkName = "name"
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
		// Where the lines end, so that a mark's line is not searched for again.
		var ends []int
		for at := range len(text) {
			if text[at] == '\n' {
				ends = append(ends, at)
			}
		}
		add := func(kind string, at int, shown string) {
			before, _ := slices.BinarySearch(ends, at)
			if shown == "" {
				start, end := 0, len(text)
				if before > 0 {
					start = ends[before-1] + 1
				}
				if before < len(ends) {
					end = ends[before]
				}
				shown = lineAt(text[start:end], at-start)
			}
			found[Mark{kind, name, 1 + before, shown}] = true
		}
		if strings.HasPrefix(strings.TrimPrefix(text, "\ufeff"), "#!") {
			add(MarkScript, 0, "")
		}
		for _, m := range readWord.FindAllStringIndex(text, -1) {
			rest := text[m[0]:]
			if pkl.NamesVariable(rest) {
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
		for _, at := range pkl.OtherUses(text) {
			add(MarkReads, at, "")
		}
		for _, m := range importWord.FindAllStringIndex(text, -1) {
			rest := text[m[0]:]
			if !plainImport.MatchString(rest) {
				add(MarkImports, m[0], "")
			}
			if i := dillImport.FindStringIndex(rest); i != nil && !asName.MatchString(rest[i[1]:]) {
				add(MarkName, m[0], "")
			}
		}
		for _, at := range otherDill(text) {
			add(MarkName, at, "")
		}
		for _, m := range placeWord.FindAllStringIndex(text, -1) {
			add(MarkPlace, m[0], "")
		}
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b Mark) int {
		return cmp.Or(strings.Compare(a.File, b.File), a.Line-b.Line, strings.Compare(a.Kind, b.Kind), strings.Compare(a.Text, b.Text))
	})
}

// otherDill are where text has the word dill in a place that could name
// something: anywhere but before a dot, in an address, and where Dill's helpers
// are given the name.
func otherDill(text string) (at []int) {
	helpers := map[int]bool{}
	for _, m := range helpersImport.FindAllStringSubmatchIndex(text, -1) {
		helpers[m[2]] = true
	}
	for _, m := range dillWord.FindAllStringIndex(text, -1) {
		before, after := text[:m[0]], text[m[1]:]
		switch {
		case helpers[m[0]]:
		case strings.HasPrefix(after, ".") || strings.HasPrefix(after, "?."):
		case strings.HasSuffix(before, `"`) && strings.HasPrefix(after, ":"):
		// A slash that ends a comment is no part of an address.
		case strings.HasSuffix(before, "/") && !strings.HasSuffix(before, "*/") && after != "" && strings.ContainsRune(":@/", rune(after[0])):
		default:
			at = append(at, m[0])
		}
	}
	return at
}

// lineAt is line, cut so that at is in it.
func lineAt(line string, at int) string {
	cut := ""
	if at > maxMarkText/2 {
		line, cut = line[at-maxMarkText/4:], "…"
	}
	if len(line) > maxMarkText {
		line = line[:maxMarkText] + "…"
	}
	return cut + strings.TrimSpace(strings.ToValidUTF8(line, ""))
}
