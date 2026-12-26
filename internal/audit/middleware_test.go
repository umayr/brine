package audit

import (
	"context"
	"strings"
	"testing"
)

func TestALongPathKeepsItsEnd(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	path := strings.Repeat("é/", 1000) + "end"
	for _, action := range []string{"stack.data.view", "stack.create"} {
		note := &objectNote{}
		NotePath(context.WithValue(t.Context(), objectNoteKey{}, note), path)
		e := entry(1)
		e.Action, e.Object = action, ""
		note.fill(&e)
		s.Record(e)
	}
	page, err := s.Read("", 0, 2)
	if err != nil || len(page.Entries) != 2 {
		t.Fatal(page, err)
	}
	if o := page.Entries[1].Object; len(o) > maxDataPath || len(o) < maxDataPath-8 || !strings.HasPrefix(o, "…") || !strings.HasSuffix(o, "é/end") {
		t.Error(len(o), o)
	}
	if o := page.Entries[0].Object; len(o) > maxObject {
		t.Error("another action's object is", len(o))
	}
}
