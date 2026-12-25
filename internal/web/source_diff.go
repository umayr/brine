package web

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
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
	old, next := splitLines(string(a)), splitLines(string(b))
	if len(old) > sourceDiffLines || len(next) > sourceDiffLines {
		return nil, "File has too many lines for an inline diff."
	}
	return compareLines(old, next), ""
}

// splitLines keeps each line's end, so that a last line without one is known.
func splitLines(text string) []string {
	s := strings.SplitAfter(text, "\n")
	if s[len(s)-1] == "" {
		s = s[:len(s)-1]
	}
	return s
}

func sourceLineOf(text, kind, prefix string) sourceLine {
	return sourceLine{kind, prefix, strings.TrimSuffix(text, "\n"), !strings.HasSuffix(text, "\n")}
}

// compareLines takes time and memory by the product of the two lengths, so the
// caller bounds them.
func compareLines(old, next []string) []sourceLine {
	width := len(next) + 1
	sub := make([]uint16, (len(old)+1)*width)
	for i := len(old) - 1; i >= 0; i-- {
		for j := len(next) - 1; j >= 0; j-- {
			if old[i] == next[j] {
				sub[i*width+j] = 1 + sub[(i+1)*width+j+1]
			} else {
				sub[i*width+j] = max(sub[(i+1)*width+j], sub[i*width+j+1])
			}
		}
	}
	out := make([]sourceLine, 0, len(old)+len(next))
	for i, j := 0, 0; i < len(old) || j < len(next); {
		switch {
		case i < len(old) && j < len(next) && old[i] == next[j]:
			out = append(out, sourceLineOf(old[i], "same", " "))
			i++
			j++
		case i < len(old) && (j == len(next) || sub[(i+1)*width+j] >= sub[i*width+j+1]):
			out = append(out, sourceLineOf(old[i], "remove", "-"))
			i++
		default:
			out = append(out, sourceLineOf(next[j], "add", "+"))
			j++
		}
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
