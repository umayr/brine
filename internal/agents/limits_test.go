package agents

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestGuessesAreCountedByTheHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l limits
		allowed := func(stack string) (n int) {
			for l.guess(stack) == nil {
				n++
			}
			return n
		}
		for range 5 {
			if err := l.guess("app"); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(30 * time.Minute)
		if n := allowed("app"); n != 15 {
			t.Fatalf("%d more after half an hour", n)
		}
		if n := allowed("other"); n != 20 {
			t.Fatalf("%d of another stack", n)
		}
		time.Sleep(30 * time.Minute)
		if n := allowed("app"); n != 5 {
			t.Fatalf("%d after an hour, not the first 5", n)
		}
		time.Sleep(2 * time.Hour)
		if n := allowed("app"); n != 20 || len(l.guesses) != 1 {
			t.Fatalf("%d after two hours, %d stacks kept", n, len(l.guesses))
		}
	})
}

// One at a time, and a person before every agent that waits.
func TestAPersonGoesNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var turn turn
		first, err := turn.enter(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		order := make(chan string, 4)
		wait := func(name string, person bool) {
			go func() {
				leave, err := turn.enter(t.Context(), person)
				if err != nil {
					order <- name + ": " + err.Error()
					return
				}
				order <- name
				time.Sleep(time.Second)
				leave()
			}()
			synctest.Wait()
		}
		wait("agent one", false)
		wait("agent two", false)
		wait("person one", true)
		wait("person two", true)
		if len(order) != 0 {
			t.Fatal("two at a time")
		}
		first()
		for _, want := range []string{"person one", "person two", "agent one", "agent two"} {
			if got := <-order; got != want {
				t.Fatalf("%s before %s", got, want)
			}
		}
		time.Sleep(time.Minute)
		// Whoever gives up leaves no turn behind.
		hold, err := turn.enter(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, err := turn.enter(t.Context(), false); !errors.Is(err, errBusy) || time.Since(started) != checkTime {
			t.Fatal(err, time.Since(started))
		}
		// An agent's plan may take planTime: a person outlasts it.
		started = time.Now()
		if _, err := turn.enter(t.Context(), true); !errors.Is(err, errBusy) || time.Since(started) <= planTime {
			t.Fatal(err, time.Since(started))
		}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := turn.enter(gone, true); !errors.Is(err, errBusy) {
			t.Fatal(err)
		}
		hold()
		if turn.taken || len(turn.waiting) != 0 {
			t.Fatalf("%+v", &turn)
		}
	})
}

// A person who compares files is told at once that the turn is taken, and keeps
// it from the others while they have it.
func TestTryingForTheTurnDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Service
		leave, err := s.turn.enter(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, _, ok := s.TryDraft(t.Context()); ok || time.Since(started) != 0 {
			t.Fatal("took a turn that was taken")
		}
		leave()
		in, done, ok := s.TryDraft(t.Context())
		if !ok {
			t.Fatal("the turn was free")
		}
		if deadline, has := in.Deadline(); !has || time.Until(deadline) != planTime {
			t.Error("not bound as an agent's plan is:", deadline)
		}
		if _, err := s.turn.enter(t.Context(), false); !errors.Is(err, errBusy) {
			t.Error("an agent got the turn too:", err)
		}
		done()
		if _, done, ok = s.TryDraft(t.Context()); !ok {
			t.Fatal("the turn was not given back")
		}
		done()
	})
}
