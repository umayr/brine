package routines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func targets(stacks ...string) []Target { return step(Stop, "", stacks...).On }

func maintained(t *testing.T, s *Service, action string, stacks ...string) Maintenance {
	t.Helper()
	if _, err := s.Maintain(context.Background(), "nas", action, targets(stacks...), alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	m, err := s.Maintenance("nas")
	must(t, err)
	return m
}

func stoppedNames(m Maintenance) (out []string) {
	for _, t := range m.Stopped {
		out = append(out, string(t.Stack))
	}
	slices.Sort(out)
	return out
}

func wantStopped(t *testing.T, m Maintenance, want ...string) {
	t.Helper()
	if got := stoppedNames(m); !slices.Equal(got, want) {
		t.Fatalf("stopped %v, want %v (run %+v)", got, want, m.Run)
	}
}

// Every stack gets its request, one after the other, whatever became of the one
// before; what was not stopped is not held, and what may have been is.
func TestStopAllGoesOnAndKeepsWhatItStopped(t *testing.T) {
	t.Parallel()
	f := &fake{apply: map[string]State{"stop b": Refused, "stop c": Unknown, "stop d": Failed}}
	s, _ := open(t, f)
	m := maintained(t, s, Stop, "a", "b", "c", "d", "e")
	if want := "stop a,stop b,stop c,stop d,stop e"; strings.Join(f.sent, ",") != want {
		t.Fatalf("sent %v", f.sent)
	}
	wantStopped(t, m, "a", "c", "d", "e")
	if m.Run.State != Failed || m.At.IsZero() || m.Stopped[0].Since != "id-stop a" || f.ran[0] != "maintain nas alice" {
		t.Fatalf("%+v %+v %v", m, m.Run, f.ran)
	}
}

// What runs is written down before the first stop is sent, and a stop of Brine
// in the middle goes on with the rest, as who started it.
func TestStopAllIsWrittenFirstAndGoesOn(t *testing.T) {
	t.Parallel()
	f := &fake{world: map[string]bool{}}
	s, path := open(t, f)
	var atFirst []string
	f.during = func() {
		if f.during = nil; true {
			atFirst = stoppedNames(mustRead(t, Open(path, f)))
			s.Stop()
		}
	}
	maintained(t, s, Stop, "a", "b", "c")
	if !slices.Equal(atFirst, []string{"a", "b", "c"}) {
		t.Fatalf("written before the first stop: %v", atFirst)
	}
	again := Open(path, f)
	t.Cleanup(func() { again.Stop(); again.Wait() })
	wantStopped(t, mustRead(t, again), "a", "b", "c")
	again.Resume(context.Background())
	again.Wait()
	if want := "stop a,stop b,stop c"; strings.Join(f.sent, ",") != want {
		t.Fatalf("sent %v", f.sent)
	}
	m := mustRead(t, again)
	wantStopped(t, m, "a", "b", "c")
	if m.Run.State != Done {
		t.Fatalf("%+v", m.Run)
	}
}

func mustRead(t *testing.T, s *Service) Maintenance {
	t.Helper()
	m, err := s.Maintenance("nas")
	must(t, err)
	return m
}

// Who may no longer is not sent for, and who started it and is gone does not go
// on after a restart. Neither leaves a stack held that was not stopped.
func TestStopAllAsksTheStandingBeforeEachStack(t *testing.T) {
	t.Parallel()
	f := &fake{}
	s, _ := open(t, f)
	may := true
	f.during = func() { may = false }
	_, err := s.Maintain(context.Background(), "nas", Stop, targets("a", "b"), alice, func() bool { return may })
	must(t, err)
	s.Wait()
	m := mustRead(t, s)
	wantStopped(t, m, "a")
	if got := states(*m.Run); got[1] != Refused || m.Run.Items[1].Reason != "not_allowed" {
		t.Fatalf("%+v", m.Run.Items)
	}

	f = &fake{world: map[string]bool{}}
	s, path := open(t, f)
	f.during = func() { s.Stop() }
	maintained(t, s, Stop, "a", "b")
	f.during, f.gone = nil, true
	again := Open(path, f)
	again.Resume(context.Background())
	again.Wait()
	m = mustRead(t, again)
	wantStopped(t, m, "a")
	if m.Run.State != Interrupted || len(f.sent) != 1 {
		t.Fatalf("%+v %v", m.Run, f.sent)
	}
}

// Halting sends nothing more; Bring back takes off what it started or found
// nothing to start of, and keeps what failed.
func TestHaltAndBringBack(t *testing.T) {
	t.Parallel()
	f := &fake{}
	s, _ := open(t, f)
	f.during = func() { f.during = nil; must(t, s.HaltMaintenance("nas")) }
	m := maintained(t, s, Stop, "a", "b", "c")
	wantStopped(t, m, "a")
	if m.Run.State != Stopped || len(f.sent) != 1 {
		t.Fatalf("%+v %v", m.Run, f.sent)
	}

	// A second Stop all keeps what the first stopped.
	m = maintained(t, s, Stop, "b", "c")
	wantStopped(t, m, "a", "b", "c")

	f.apply, f.sent = map[string]State{"start b": Failed, "start c": Skipped}, nil
	back := m.Stopped
	_, err := s.Maintain(context.Background(), "nas", Start, back, alice, yes)
	must(t, err)
	s.Wait()
	m = mustRead(t, s)
	wantStopped(t, m, "b")
	if len(f.sent) != 3 || f.targets[len(f.targets)-1].Since == "" {
		t.Fatalf("%v %+v", f.sent, f.targets)
	}

	must(t, s.Dismiss("nas"))
	if m = mustRead(t, s); m.Run != nil || len(m.Stopped) != 0 || held(s, "id:b") {
		t.Fatalf("%+v", m)
	}
}

// A host's maintenance is no routine: none of the ways to a routine reach it.
func TestMaintenanceIsNoRoutine(t *testing.T) {
	t.Parallel()
	f := &fake{}
	s, _ := open(t, f)
	m := maintained(t, s, Stop, "a")
	id := maintenanceID("nas")
	all, err := s.List()
	must(t, err)
	_, getErr := s.Get(context.Background(), id)
	_, planErr := s.Plan(context.Background(), id, alice)
	_, saveErr := s.Save(Routine{ID: id, Version: 1, Name: "x", Steps: []Step{step(Stop, "", "a")}})
	for _, err := range []error{getErr, planErr, saveErr, s.Delete(id, 1), s.Halt(id, m.Run.ID)} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("reached as a routine: %v", err)
		}
	}
	if len(all) != 0 || !held(s, "id:a") || held(s, "id:b") {
		t.Fatalf("listed %+v", all)
	}
	if _, err := s.Maintain(context.Background(), "nas", Stop, nil, alice, yes); !errors.Is(err, ErrNothing) {
		t.Errorf("nothing to stop: %v", err)
	}
}

func held(s *Service, identity string) bool {
	_, ok := s.Held(identity)
	return ok
}

// While the routines cannot be read, no stack is known not to be stopped for
// maintenance.
func TestUnreadableRoutinesHoldEveryStack(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "routines.json")
	must(t, os.WriteFile(path, []byte("{broken"), 0o600))
	if !held(Open(path, &fake{}), "id:a") {
		t.Fatal("a stack counts as not stopped for maintenance")
	}
}
