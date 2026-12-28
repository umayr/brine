package web

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/umayr/brine/internal/textdiff"
)

type sourceDiff struct {
	Path, Change, Unavailable string
	BeforeBytes, AfterBytes   int
	Lines                     []sourceLine
}
type sourceLine struct {
	Kind         string
	Prefix       string
	Text         string
	Unterminated bool
}

const sourceDiffFiles = 8
const sourceDiffLines = 256
const sourceDiffBytes = 16 << 10

// Bound both the rendered input and the quadratic LCS table. Always keep
// file-level change status, even for files too large for an inline text diff.
func sourceLines(a, b []byte) ([]sourceLine, string) {
	if len(a) > sourceDiffBytes || len(b) > sourceDiffBytes {
		return nil, "File is too large for an inline diff."
	}
	if !utf8.Valid(a) || !utf8.Valid(b) || bytes.ContainsRune(a, 0) || bytes.ContainsRune(b, 0) {
		return nil, "This file is not text."
	}
	old, next := textdiff.Split(string(a)), textdiff.Split(string(b))
	if len(old) > sourceDiffLines || len(next) > sourceDiffLines {
		return nil, "File has too many lines for an inline diff."
	}
	return sourceLinesOf(textdiff.Compare(old, next)), ""
}

func sourceLineOf(text, kind, prefix string) sourceLine {
	return sourceLine{kind, prefix, strings.TrimSuffix(text, "\n"), !strings.HasSuffix(text, "\n")}
}

func sourceLinesOf(lines []textdiff.Line) []sourceLine {
	out := make([]sourceLine, len(lines))
	for i, l := range lines {
		kind := "same"
		switch l.Kind {
		case '-':
			kind = "remove"
		case '+':
			kind = "add"
		}
		out[i] = sourceLineOf(l.Text, kind, string(l.Kind))
	}
	return out
}

func diffSource(current, candidate map[string][]byte, compare bool) []sourceDiff {
	all := map[string]bool{}
	for k := range current {
		all[k] = true
	}
	for k := range candidate {
		all[k] = true
	}
	var rows []sourceDiff
	shown := 0
	for _, k := range slices.Sorted(maps.Keys(all)) {
		a, hasA := current[k]
		b, hasB := candidate[k]
		d := sourceDiff{Path: k, BeforeBytes: len(a), AfterBytes: len(b)}
		switch {
		case !hasA:
			d.Change = "Add"
		case !hasB:
			d.Change = "Remove"
		case !bytes.Equal(a, b):
			d.Change = "Change"
		default:
			d.Change = "Unchanged"
		}
		if compare && d.Change != "Unchanged" {
			if shown < sourceDiffFiles {
				d.Lines, d.Unavailable = sourceLines(a, b)
				shown++
			} else {
				d.Unavailable = "Inline diff omitted after the first eight changed files."
			}
		}
		rows = append(rows, d)
	}
	return rows
}
