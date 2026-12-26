package audit

import (
	"testing"
	"testing/synctest"
	"time"
)

// Requests that are alike leave one entry an hour, with their number.
func TestRepeatsAreCountedByTheHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := Open(t.TempDir(), 0)
		read := func(stack string) {
			s.recordRepeat(Entry{Time: time.Now(), Actor: "token:bot", Action: "agent.call", Object: "read_stack", Stack: stack, Result: ResultAccepted, Below: "propose"})
		}
		counts := func(stack string) (out []int) {
			t.Helper()
			page, err := s.Read("agent.call", 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page.Entries {
				if e.Stack == stack {
					out = append([]int{e.Count}, out...)
				}
			}
			return out
		}
		expect := func(when string, want ...int) {
			t.Helper()
			got := counts("app")
			if len(got) != len(want) {
				t.Fatalf("%s: %v, want %v", when, got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("%s: %v, want %v", when, got, want)
				}
			}
		}
		for range 100 {
			read("app")
			time.Sleep(time.Second)
		}
		read("other")
		expect("at once", 0)
		time.Sleep(time.Hour)
		expect("after an hour", 0, 99)
		read("app")
		read("app")
		expect("within the next", 0, 99)
		time.Sleep(time.Hour)
		expect("after two", 0, 99, 2)
		time.Sleep(3 * time.Hour)
		s.mu.Lock()
		counted := len(s.repeats)
		s.mu.Unlock()
		if counted != 0 {
			t.Error("a quiet token is still counted")
		}
		read("app")
		read("app")
		s.Flush()
		expect("when Brine stops", 0, 99, 2, 0, 1)
		if got := counts("other"); len(got) != 1 {
			t.Error("another stack's:", got)
		}
	})
}
