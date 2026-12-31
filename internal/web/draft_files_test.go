package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/textdiff"
)

func TestHidesText(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text string
		want bool
	}{
		"plain":                 {"image = \"web:1\"\n\t// ok\n", false},
		"other letters":         {"// Grüße, 日本語, עברית, 👍 ⚠\n", false},
		"combining accent":      {"// e\u0301\n", false},
		"Windows line ends":     {"a\r\nb\r\n", false},
		"lone CR":               {"a\rb\n", true},
		"CR at the end":         {"a\r", true},
		"override":              {"a\u202eb", true},
		"zero width space":      {"a\u200bb", true},
		"no-break space":        {"a\u00a0b", true},
		"ideographic space":     {"a\u3000b", true},
		"line separator":        {"a\u2028b", true},
		"Hangul filler":         {"a\u3164b", true},
		"half-width filler":     {"a\uffa0b", true},
		"Hangul jamo filler":    {"a\u115fb", true},
		"empty braille":         {"a\u2800b", true},
		"variation selector":    {"a\ufe0fb", true},
		"variation supplement":  {"a\U000e0101b", true},
		"tag":                   {"a\U000e0041b", true},
		"grapheme joiner":       {"a\u034fb", true},
		"Khmer inherent vowel":  {"a\u17b4b", true},
		"private use":           {"a\ue000b", true},
		"unassigned":            {"a\u0378b", true},
		"control":               {"a\x1bb", true},
		"Mongolian variation 1": {"a\u180bb", true},
	} {
		if got := hidesText(c.text); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Every way to compare gives back both texts, less the lines they share.
func TestDraftLinesLoseNothing(t *testing.T) {
	t.Parallel()
	big := func(line string) (out string) {
		for range 2100 {
			out += line + "\n"
			line += "x"
			if len(line) > 50 {
				line = line[:3]
			}
		}
		return out
	}
	for name, c := range map[string][2]string{
		"empty":    {"", "a\nb"},
		"emptied":  {"a\nb\n", ""},
		"no end":   {"a\nb", "a\nb\n"},
		"middle":   {"a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl", "a\nb\nc\nd\ne\nf\nX\nh\ni\nj\nk\nl"},
		"two ends": {"0\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n", "x\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\ny\n"},
		"whole":    {big("old"), big("new")},
	} {
		lines, whole := draftLines(c[0], c[1])
		if whole != (name == "whole") {
			t.Errorf("%s: whole is %v", name, whole)
		}
		count := map[string]map[string]int{"remove": {}, "add": {}, "same": {}}
		for _, l := range lines {
			if l.Kind != "skip" {
				count[l.Kind][l.Text]++
			}
		}
		have := func(text string) map[string]int {
			out := map[string]int{}
			for _, l := range textdiff.Split(text) {
				out[sourceLineOf(l, "", "").Text]++
			}
			return out
		}
		before, after := have(c[0]), have(c[1])
		for line, n := range before {
			if more := n - after[line]; more > count["remove"][line] {
				t.Errorf("%s: %q is removed and not shown", name, line)
			}
		}
		for line, n := range after {
			if more := n - before[line]; more > count["add"][line] {
				t.Errorf("%s: %q is added and not shown", name, line)
			}
		}
	}
}

// The counts beside a file's name are of compared lines, and none where the two
// texts were not compared.
func TestDraftFilesCountTheirLines(t *testing.T) {
	t.Parallel()
	big := func(word string) string { return strings.Repeat(word+"\n", 3000) }
	files := draftFiles(map[string]string{"a": "one\ntwo\n", "b": big("old")}, map[string]string{"a": "one\n2\n3\n", "b": big("new")})
	if files[0].Added != 2 || files[0].Removed != 1 || files[1].Added+files[1].Removed != 0 {
		t.Fatalf("%+v %d %d", files[0], files[1].Added, files[1].Removed)
	}
}

// A changed file's count says that it changed, so no word does.
func TestDraftFileSays(t *testing.T) {
	for want, f := range map[string]draftFile{
		"":        {Added: 2, Removed: 1},
		"changed": {},
		"deleted": {Deleted: true, Removed: 3},
		"new file, also changed in the repository": {New: true, Added: 1, Conflict: true},
		"also changed in the repository":           {Added: 1, Conflict: true},
	} {
		if got := f.Says(); got != want {
			t.Errorf("%+v: %q, want %q", f, got, want)
		}
	}
}
