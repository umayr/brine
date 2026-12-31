// Package textdiff compares two texts line by line.
package textdiff

import (
	"fmt"
	"slices"
	"strings"
)

// Line is one line of a comparison. Kind is ' ' for one both texts have, '-' for
// one only the old has and '+' for one only the new has.
type Line struct {
	Kind byte
	Text string // with its end, so that a last line without one is known
}

// Table bounds the comparison of one file that a page shows: lines before times
// after.
const Table = 4 << 20

// Split cuts text into lines, each with its end.
func Split(text string) []string {
	s := strings.SplitAfter(text, "\n")
	if s[len(s)-1] == "" {
		s = s[:len(s)-1]
	}
	return s
}

// Compare takes time and memory by the product of the two lengths, so the caller
// bounds them, the shorter to less than 65536.
func Compare(old, next []string) []Line {
	width := len(next) + 1
	sub := make([]uint16, (len(old)+1)*width)
	for i, o := range slices.Backward(old) {
		for j, n := range slices.Backward(next) {
			if o == n {
				sub[i*width+j] = 1 + sub[(i+1)*width+j+1]
			} else {
				sub[i*width+j] = max(sub[(i+1)*width+j], sub[i*width+j+1])
			}
		}
	}
	out := make([]Line, 0, len(old)+len(next))
	for i, j := 0, 0; i < len(old) || j < len(next); {
		switch {
		case i < len(old) && j < len(next) && old[i] == next[j]:
			out = append(out, Line{' ', old[i]})
			i++
			j++
		case i < len(old) && (j == len(next) || sub[(i+1)*width+j] >= sub[i*width+j+1]):
			out = append(out, Line{'-', old[i]})
			i++
		default:
			out = append(out, Line{'+', next[j]})
			j++
		}
	}
	return out
}

// Lines compares two texts of any length. Where what lies between their common
// start and end makes a table of more than table cells, all of it is replaced,
// and whole is true.
func Lines(before, after string, table int) (out []Line, whole bool) {
	old, next := Split(before), Split(after)
	head := 0
	for head < min(len(old), len(next)) && old[head] == next[head] {
		head++
	}
	tail := 0
	for tail < min(len(old), len(next))-head && old[len(old)-1-tail] == next[len(next)-1-tail] {
		tail++
	}
	add := func(kind byte, lines []string) {
		for _, l := range lines {
			out = append(out, Line{kind, l})
		}
	}
	add(' ', old[:head])
	a, b := old[head:len(old)-tail], next[head:len(next)-tail]
	if len(a) > 0 && len(b) > 0 && len(a) > table/len(b) {
		whole = true
		add('-', a)
		add('+', b)
	} else {
		out = append(out, Compare(a, b)...)
	}
	add(' ', old[len(old)-tail:])
	return out, whole
}

const (
	context = 3       // unchanged lines around a change
	table   = 4 << 20 // as for Lines
)

// Unified is the difference of two texts in the unified format, without the
// lines that name the files. It stops before the line that would make it longer
// than limit bytes, and cut is then true.
func Unified(before, after string, limit int) (diff string, cut bool) {
	lines, _ := Lines(before, after, table)
	var changes []int
	for i, l := range lines {
		if l.Kind != ' ' {
			changes = append(changes, i)
		}
	}
	var b strings.Builder
	write := func(text string) bool {
		if cut = cut || b.Len()+len(text) > limit; !cut {
			b.WriteString(text)
		}
		return !cut
	}
	old, next, at := 0, 0, 0 // lines of each text before lines[at]
	for i := 0; i < len(changes); {
		from := max(changes[i]-context, at)
		for i+1 < len(changes) && changes[i+1]-changes[i] <= 2*context+1 {
			i++
		}
		to := min(changes[i]+context+1, len(lines))
		i++
		old, next = old+from-at, next+from-at // only unchanged lines are skipped
		a, z := 0, 0
		for _, l := range lines[from:to] {
			if l.Kind != '+' {
				a++
			}
			if l.Kind != '-' {
				z++
			}
		}
		if !write(fmt.Sprintf("@@ -%s +%s @@\n", span(old, a), span(next, z))) {
			break
		}
		for _, l := range lines[from:to] {
			text := string(l.Kind) + l.Text
			if !strings.HasSuffix(text, "\n") {
				text += "\n\\ No newline at end of file\n"
			}
			if !write(text) {
				return b.String(), true
			}
		}
		old, next, at = old+a, next+z, to
	}
	return b.String(), cut
}

// span is a hunk's range: an empty one is named by the line before it.
func span(before, count int) string {
	if count > 0 {
		before++
	}
	return fmt.Sprintf("%d,%d", before, count)
}
