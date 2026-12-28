package agents

import (
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/drafts"
)

func TestChangesGiveNoMoreThanReadingTheStack(t *testing.T) {
	saved := map[string]string{"compose.pkl": "a\nb\n", "kept": "kept\n", "blob": "hidden\x00value\n"}
	got := changes(proposal{source: saved, Draft: drafts.Draft{Files: map[string]string{"compose.pkl": "a\nc\n", "blob": "guess\n", "extra": "x\n"}}})
	want := []FileChange{
		{File: "blob", NotCompared: "it is not text"},
		{File: "compose.pkl", Diff: "@@ -1,2 +1,2 @@\n a\n-b\n+c\n"},
		{File: "extra", New: true, Diff: "@@ -0,0 +1,1 @@\n+x\n"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	// A file too large to read is left out on both sides, whatever was sent.
	large := map[string]string{"large": strings.Repeat("secret\n", maxFileText/7+1)}
	for _, sent := range []string{large["large"], "secret\n"} {
		got := changes(proposal{source: large, Draft: drafts.Draft{Files: map[string]string{"large": sent}}})
		if len(got) != 1 || got[0].Diff != "" || got[0].NotCompared == "" {
			t.Errorf("%+v", got)
		}
	}
}

func TestChangesOfANewStackAreAllNewAndCut(t *testing.T) {
	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		files[name] = strings.Repeat("0123456789\n", 4000)
	}
	got := changes(proposal{Draft: drafts.Draft{New: true, Files: files}})
	size := 0
	for _, c := range got {
		size += len(c.Diff)
		if !c.New || !c.Cut || len(c.Diff) > maxFileDiff {
			t.Errorf("%s: new %v, cut %v, %d bytes", c.File, c.New, c.Cut, len(c.Diff))
		}
	}
	if len(got) != len(files) || size > maxDiffText {
		t.Errorf("%d files, %d bytes", len(got), size)
	}
}
