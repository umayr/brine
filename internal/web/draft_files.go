package web

import (
	"fmt"
	"maps"
	"slices"
	"unicode"

	"github.com/umayr/brine/internal/store"
)

// draftFile is one file a draft changes, with every line that it removes and
// adds. Nothing of that is left out: where a line by line comparison would be too
// much work, all of the old text comes before all of the new.
type draftFile struct {
	Path string
	New  bool // there is no such file yet
	// Deleted and Conflict are set for the change of a repository's stack.
	Deleted  bool
	Conflict bool
	Lines    []sourceLine
	// Whole says that Lines are the two texts and no comparison.
	Whole bool
	// Unshown is why Lines are not all there is. The draft cannot be accepted.
	Unshown string
	Hidden  bool // the new text holds characters that do not show
}

// How is what becomes of the file, in a word.
func (f draftFile) How() string {
	switch {
	case f.Deleted:
		return "deleted"
	case f.New:
		return "new"
	}
	return "changed"
}

const (
	// draftTable bounds the comparison of one file: lines before times after.
	draftTable = 4 << 20
	// draftContext is how many unchanged lines stand beside a changed one.
	draftContext = 3
	// maxReviewLines and maxReviewBytes bound what one page shows. A browser
	// could not show more, and nobody would read it.
	maxReviewLines = 40_000
	maxReviewBytes = 4 << 20
)

// draftFiles are the files that differ, whatever their number and size.
func draftFiles(before, after map[string]string) (out []draftFile) {
	lines, size := 0, 0
	for _, name := range slices.Sorted(maps.Keys(after)) {
		old, was := before[name]
		if was && old == after[name] {
			continue
		}
		f := draftFile{Path: name, New: !was, Hidden: hidesText(after[name])}
		if store.IsBinary([]byte(old)) {
			f.Unshown = "The file it replaces is not text, so what would be lost cannot be shown."
		}
		f.Lines, f.Whole = draftLines(old, after[name])
		if f.Unshown != "" {
			f.Lines = slices.DeleteFunc(f.Lines, func(l sourceLine) bool { return l.Kind != "add" })
		}
		for _, l := range f.Lines {
			lines++
			size += len(l.Text)
		}
		if lines > maxReviewLines || size > maxReviewBytes {
			f.Lines, f.Unshown = nil, "There is too much text to show on one page. It has to be split."
		}
		out = append(out, f)
	}
	return out
}

// draftUnshown is why a draft cannot be shown whole, or empty.
func draftUnshown(files []draftFile) string {
	for _, f := range files {
		if f.Unshown != "" {
			return "Not all of " + f.Path + " can be shown, and what nobody can read nobody should accept. " + f.Unshown
		}
	}
	return ""
}

// draftLines compares two texts. Only lines that both have are left out, and
// counted.
func draftLines(before, after string) (out []sourceLine, whole bool) {
	old, next := splitLines(before), splitLines(after)
	head := 0
	for head < min(len(old), len(next)) && old[head] == next[head] {
		head++
	}
	tail := 0
	for tail < min(len(old), len(next))-head && old[len(old)-1-tail] == next[len(next)-1-tail] {
		tail++
	}
	for _, l := range old[:head] {
		out = append(out, sourceLineOf(l, "same", " "))
	}
	a, b := old[head:len(old)-tail], next[head:len(next)-tail]
	if len(a) > 0 && len(b) > 0 && len(a) > draftTable/len(b) {
		whole = true
		for _, l := range a {
			out = append(out, sourceLineOf(l, "remove", "-"))
		}
		for _, l := range b {
			out = append(out, sourceLineOf(l, "add", "+"))
		}
	} else {
		out = append(out, compareLines(a, b)...)
	}
	for _, l := range old[len(old)-tail:] {
		out = append(out, sourceLineOf(l, "same", " "))
	}
	return foldSame(out), whole
}

// foldSame puts one line in place of a long run of unchanged ones.
func foldSame(lines []sourceLine) (out []sourceLine) {
	for i := 0; i < len(lines); {
		end := i
		for end < len(lines) && lines[end].Kind == "same" {
			end++
		}
		if end == i {
			out = append(out, lines[i])
			i++
			continue
		}
		from, to := i, end
		if i > 0 {
			from += draftContext
		}
		if end < len(lines) {
			to -= draftContext
		}
		if to-from < 2 {
			out = append(out, lines[i:end]...)
		} else {
			out = append(out, lines[i:from]...)
			out = append(out, sourceLine{Kind: "skip", Prefix: "…", Text: fmt.Sprintf("%d unchanged lines", to-from)})
			out = append(out, lines[to:end]...)
		}
		i = end
	}
	return out
}

// hidesText reports whether text holds what a page does not show, shows as
// something else, or shows in another order than it is read. It goes by what
// Unicode says of each character.
func hidesText(text string) bool {
	runes := []rune(text)
	for i, r := range runes {
		switch {
		case r == '\n', r == '\t', r == ' ':
		case r == '\r':
			// Only at the end of a line.
			if i+1 == len(runes) || runes[i+1] != '\n' {
				return true
			}
		case !unicode.IsPrint(r), // controls, formats, spaces, private and unassigned
			// With the formats, these are Unicode's Default_Ignorable_Code_Point.
			// Letters and marks are among them.
			unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector),
			// Two symbols without ink: a braille pattern with no dots and a
			// musical note with no head.
			r == '\u2800', r == '\U0001d159':
			return true
		}
	}
	return false
}
