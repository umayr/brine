package audit

import (
	"slices"
	"testing"
	"time"
)

func TestReadAttemptsTellsAnOperationOnce(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 1<<20)
	now := time.Now()
	record := func(object, action, result, op string) {
		now = now.Add(time.Second)
		s.Record(Entry{Time: now, Actor: "admin", Action: action, Object: object, Result: result, Op: op})
	}
	// Two runs of one action on one stack, the second still going, and a third
	// whose entries name no attempt.
	record("first", "stack.restart", ResultStarted, "a")
	record("first", "stack.restart", ResultStarted, "b")
	record("first", "stack.restart", ResultError, "a")
	record("second", "stack.stop", ResultStarted, "")
	record("second", "stack.stop", ResultAccepted, "")
	// A started entry that only its result names a stack for.
	record("", "stack.start", ResultStarted, "c")
	record("third", "stack.start", ResultAccepted, "c")

	shown := func(filter string, offset, limit int) (out []string, total int) {
		page, err := s.ReadAttempts(filter, "", offset, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			out = append(out, e.Object+" "+e.Result+" "+e.Op)
		}
		return out, page.Total
	}
	want := []string{"third accepted c", "second accepted ", "second started ", "first error a", "first started b"}
	got, total := shown("", 0, 10)
	if !slices.Equal(got, want) || total != len(want) {
		t.Errorf("got %q of %d", got, total)
	}
	if got, total := shown("", 3, 1); !slices.Equal(got, want[3:4]) || total != len(want) {
		t.Errorf("a page: %q of %d", got, total)
	}
	// What started and ended is not "started" any more.
	if got, total := shown("started", 0, 10); total != 2 {
		t.Errorf("started: %q of %d", got, total)
	}
	if _, total := shown("third", 0, 10); total != 1 {
		t.Errorf("by the stack its result names: %d", total)
	}
}
