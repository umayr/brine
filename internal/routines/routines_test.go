package routines

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// fake answers each item, named "action stack", with the state named for it,
// and records what was sent.
type fake struct {
	plan, apply map[string]State
	outcome     State
	sent        []string
	discarded   []string
	withdrawn   []string
	planning    func(Item)
	befores     []Before
	missed      []string
	during      func()
	// world is what the host has been sent, by request ID; nil where a test
	// does not ask. at is called at each point of a send.
	world map[string]bool
	at    func(point string, it Item)
	// ran is how each item was run: "apply" or "schedule".
	ran    []string
	asked  []Question
	gone   bool
	awaits int
	// targets are those that Maintain was called with.
	targets []Target
}

func key(it Item) string { return it.Action + " " + string(it.ID) }

func (f *fake) Plan(_ context.Context, _ Person, _ Target, it Item, _ Before) Item {
	if f.planning != nil {
		f.planning(it)
	}
	it.State, it.RequestID = Planned, "review-"+key(it)
	if state := f.plan[key(it)]; state != "" {
		it.State = state
	}
	return it
}

func (f *fake) Discard(it Item) { f.discarded = append(f.discarded, it.RequestID) }

func (f *fake) Withdraw(it Item) { f.withdrawn = append(f.withdrawn, it.RequestID) }

func (f *fake) Maintain(_ context.Context, who Person, host string, m Target, it Item, sent func(Item) bool) Item {
	f.ran, f.targets = append(f.ran, "maintain "+host+" "+who.Name), append(f.targets, m)
	return f.run(it, Before{}, sent)
}

func (f *fake) Apply(ctx context.Context, who Person, m Target, it Item, before Before, sent func(Item) bool) Item {
	f.ran = append(f.ran, "apply "+who.Name)
	return f.run(it, before, sent)
}

func (f *fake) run(it Item, before Before, sent func(Item) bool) Item {
	point := func(name string) {
		if f.at != nil {
			f.at(name, it)
		}
	}
	id := "id-" + key(it)
	point("entry")
	it.RequestID = id
	if !sent(it) {
		it.State = NotRun
		return it
	}
	point("named")
	if f.world != nil {
		f.world[id] = true
	}
	f.sent, f.befores = append(f.sent, key(it)), append(f.befores, before)
	if f.during != nil {
		f.during()
	}
	point("sent")
	it.State = Succeeded
	if state := f.apply[key(it)]; state != "" {
		it.State = state
	}
	if it.Action == Stop {
		it.Changes = []string{"stop the stack"}
	}
	return it
}

func (f *fake) Schedule(_ context.Context, _ Routine, _ Target, it Item, before Before, sent func(Item) bool) Item {
	f.ran = append(f.ran, "schedule")
	return f.run(it, before, sent)
}

func (f *fake) Await(_ context.Context, it Item) Item {
	f.awaits++
	it.State = Succeeded
	return it
}

func (f *fake) Resume(ctx context.Context, _ Person) (context.Context, bool) { return ctx, !f.gone }

func (f *fake) Asked(_ context.Context, _ Routine, run Run) { f.asked = append(f.asked, run.Question) }

func (f *fake) Outcome(_ context.Context, it Item) Item {
	switch {
	case f.outcome != "":
		it.State = f.outcome
	case f.world != nil && f.world[it.RequestID]:
		it.State = Running // as a record that is not final
	case f.world != nil:
		it.State = NotRun
	}
	return it
}

func (f *fake) CanSchedule() bool { return true }

func (f *fake) Missed(_ context.Context, _ Routine, reason string) {
	f.missed = append(f.missed, reason)
}

var alice = Person{By: "user:alice", Name: "alice"}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, f *fake) (*Service, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routines.json")
	s := Open(path, f)
	t.Cleanup(func() { s.Stop(); s.Wait() })
	return s, path
}

func step(action, then string, stacks ...string) Step {
	out := Step{Action: action, OnFailure: then}
	for _, name := range stacks {
		m := Target{Stack: store.StackID(name), Identity: "id:" + name}
		if action == Job {
			m.Job = "copy"
		}
		out.On = append(out.On, m)
	}
	return out
}

func save(t *testing.T, s *Service, steps ...Step) Routine {
	t.Helper()
	r, err := s.Save(Routine{Name: "nightly", Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func latest(t *testing.T, s *Service, id string) Run {
	t.Helper()
	s.Wait()
	v, err := s.Get(context.Background(), id)
	if err != nil || len(v.Runs) == 0 {
		t.Fatalf("get %v %+v", err, v)
	}
	return v.Runs[0]
}

func states(run Run) (out []State) {
	for _, it := range run.Items {
		out = append(out, it.State)
	}
	return out
}

func planned(t *testing.T, s *Service, id string) Run {
	t.Helper()
	if _, err := s.Plan(context.Background(), id, alice); err != nil {
		t.Fatal(err)
	}
	return latest(t, s, id)
}

func yes() bool { return true }

func started(t *testing.T, s *Service, id string) Run {
	t.Helper()
	run := planned(t, s, id)
	must(t, s.Start(context.Background(), id, run.ID, alice, yes))
	return latest(t, s, id)
}

func TestItemsGoInTheOrderWritten(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	r := save(t, s, step(Stop, "", "a", "b"), step(Backup, "", "b", "a"), step(Start, "", "b"))
	if run := started(t, s, r.ID); run.State != Done {
		t.Fatalf("%s %v", run.State, states(run))
	}
	want := []string{"stop a", "stop b", "backup b", "backup a", "start b"}
	if !slices.Equal(f.sent, want) {
		t.Errorf("sent %v", f.sent)
	}
	// Each stack is known to have been stopped by the routine until it starts it.
	if !f.befores[2].Stopped || !f.befores[2].Touched || !f.befores[4].Stopped {
		t.Errorf("before: %+v", f.befores)
	}
}

func TestWhatFollowsAnItemThatDidNotSucceed(t *testing.T) {
	for _, c := range []struct {
		end    State
		then   string
		states []State
	}{
		{Failed, StopHere, []State{Succeeded, Failed, NotRun, NotRun}},
		{Refused, StopHere, []State{Succeeded, Refused, NotRun, NotRun}},
		{Failed, GoOn, []State{Succeeded, Failed, Succeeded, Succeeded}},
		{Refused, GoOn, []State{Succeeded, Refused, Succeeded, Succeeded}},
		{Waiting, StopHere, []State{Succeeded, Waiting, NotRun, NotRun}},
		{Unknown, StopHere, []State{Succeeded, Unknown, NotRun, NotRun}},
		{Waiting, GoOn, []State{Succeeded, Waiting, Succeeded, Succeeded}},
		{Unknown, GoOn, []State{Succeeded, Unknown, Succeeded, Succeeded}},
	} {
		f := &fake{apply: map[string]State{"restart b": c.end}}
		s, _ := open(t, f)
		r := save(t, s, step(Restart, c.then, "a", "b", "c"), step(Stop, "", "a"))
		if run := started(t, s, r.ID); run.State != Failed || !slices.Equal(states(run), c.states) {
			t.Errorf("%s, %s: %s %v, want %v", c.end, c.then, run.State, states(run), c.states)
		}
	}
}

// Other stacks go on after an outcome that is not known, or a wait; the stack
// itself gets nothing more. After a failure it still does, so that it is
// started again.
func TestWhatFollowsForTheSameStack(t *testing.T) {
	for end, want := range map[State][]State{
		Unknown: {Succeeded, Unknown, Succeeded, Refused, Succeeded},
		Waiting: {Succeeded, Waiting, Succeeded, Refused, Succeeded},
		Failed:  {Succeeded, Failed, Succeeded, Succeeded, Succeeded},
		Refused: {Succeeded, Refused, Succeeded, Succeeded, Succeeded},
	} {
		f := &fake{apply: map[string]State{"backup a": end}}
		s, _ := open(t, f)
		r := save(t, s, step(Stop, "", "a"), step(Backup, GoOn, "a", "b"), step(Start, "", "a", "b"))
		run := started(t, s, r.ID)
		if run.State != Failed || !slices.Equal(states(run), want) {
			t.Errorf("%s: %s %v, want %v", end, run.State, states(run), want)
		}
		held := end == Unknown || end == Waiting
		if slices.Contains(f.sent, "start a") == held || held && run.Items[3].Reason != unresolved {
			t.Errorf("%s: sent %v, %+v", end, f.sent, run.Items[3])
		}
	}
}

func TestAPlannedStopIsKnownWhenWhatFollowsIsPlanned(t *testing.T) {
	stop := Item{ID: "a", Action: Stop, State: Planned, Changes: []string{"stop container web"}}
	idle := Item{ID: "a", Action: Stop, State: Planned}
	start := Item{ID: "a", Action: Start, State: Planned}
	update := Item{ID: "a", Action: Update, State: Pending}
	for name, c := range map[string]struct {
		ahead   []Item
		stopped bool
	}{
		"a planned stop":        {[]Item{stop}, true},
		"of another stack":      {[]Item{{ID: "b", Action: Stop, State: Planned, Changes: stop.Changes}}, false},
		"with nothing to stop":  {[]Item{idle}, false},
		"started again":         {[]Item{stop, start}, false},
		"a stop that was tried": {[]Item{{ID: "a", Action: Stop, State: Failed, Changes: stop.Changes}}, false},
	} {
		items := append(slices.Clone(c.ahead), update)
		if got := before(nil, items, len(c.ahead)); got.Stopped != c.stopped {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestOnlyAFreshPlanByTheSamePersonStarts(t *testing.T) {
	f := &fake{plan: map[string]State{"restart b": Refused}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, GoOn, "a", "b"))
	ctx := context.Background()

	run := planned(t, s, r.ID)
	if run.State != Blocked || !errors.Is(s.Start(ctx, r.ID, run.ID, alice, yes), ErrNotPlanned) {
		t.Fatalf("a blocked plan started: %s", run.State)
	}
	f.plan = map[string]State{"restart b": UpToDate}
	run = planned(t, s, r.ID)
	if err := s.Start(ctx, r.ID, run.ID, Person{By: "user:bob"}, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("another person's plan: %v", err)
	}
	r.Steps = []Step{step(Restart, "", "a")}
	if _, err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, r.ID, run.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("plan of the routine before it changed: %v", err)
	}
	run = started(t, s, r.ID)
	if err := s.Start(ctx, r.ID, run.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("a finished run started again: %v", err)
	}
	if err := s.Start(ctx, r.ID, "run_none", alice, yes); !errors.Is(err, ErrNoRun) {
		t.Errorf("no run: %v", err)
	}
}

func TestRoleIsAskedBeforeEveryItem(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, "", "a", "b"))
	run := planned(t, s, r.ID)
	may := true
	f.during = func() { may = false }
	must(t, s.Start(context.Background(), r.ID, run.ID, alice, func() bool { return may }))
	run = latest(t, s, r.ID)
	if run.Items[1].State != Refused || run.Items[1].Reason != "not_allowed" || len(f.sent) != 1 {
		t.Fatalf("%+v sent %v", run.Items, f.sent)
	}
}

func TestAPersonStopsARun(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, GoOn, "a", "b"))
	ctx := context.Background()
	run := planned(t, s, r.ID)
	if err := s.Halt(r.ID, run.ID); !errors.Is(err, ErrNotRunning) {
		t.Errorf("stopped a plan: %v", err)
	}
	f.during = func() { must(t, s.Halt(r.ID, run.ID)) }
	must(t, s.Start(ctx, r.ID, run.ID, alice, yes))
	// What is in flight ends by itself; nothing more is sent.
	if got := latest(t, s, r.ID); got.State != Stopped || !slices.Equal(states(got), []State{Succeeded, NotRun}) || len(f.sent) != 1 {
		t.Fatalf("%s %v sent %v", got.State, states(got), f.sent)
	}
	if err := s.Halt(r.ID, run.ID); !errors.Is(err, ErrNotRunning) {
		t.Errorf("stopped twice: %v", err)
	}
	if err := s.Halt(r.ID, "run_none"); !errors.Is(err, ErrNoRun) {
		t.Errorf("no run: %v", err)
	}
}

func TestAPersonStopsAPlan(t *testing.T) {
	f := &fake{plan: map[string]State{"restart a": UpToDate}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, "", "a", "b", "c", "d"))
	ctx := context.Background()
	f.planning = func(it Item) {
		if it.ID == "c" {
			v, _ := s.Get(ctx, r.ID)
			must(t, s.Halt(r.ID, v.Runs[0].ID))
		}
	}
	run := planned(t, s, r.ID)
	// Nothing was sent, so all of it is left, also what had nothing to do.
	if run.State != Stopped || !slices.Equal(states(run), []State{NotRun, NotRun, NotRun, NotRun}) {
		t.Fatalf("%s %v", run.State, states(run))
	}
	if !slices.Equal(f.discarded, []string{"review-restart b", "review-restart c"}) {
		t.Errorf("discarded %v", f.discarded)
	}
	if err := s.Start(ctx, r.ID, run.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("a stopped plan started: %v", err)
	}
	f.planning, f.plan = nil, nil
	if _, err := s.Continue(ctx, r.ID, run.ID, alice); err != nil {
		t.Fatal(err)
	}
	if next := latest(t, s, r.ID); next.State != Planned || len(next.Items) != 4 {
		t.Fatalf("%s %+v", next.State, next.Items)
	}
}

// Stopping the plan of what is left of a run does not make an item whose outcome
// is not known one that is sent.
func TestStoppingThePlanOfAContinuationKeepsWhatIsUnknown(t *testing.T) {
	f := &fake{apply: map[string]State{"restart a": Unknown}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, "", "a", "b", "c"))
	ctx := context.Background()
	unknown := started(t, s, r.ID)
	f.planning = func(it Item) {
		v, _ := s.Get(ctx, r.ID)
		must(t, s.Halt(r.ID, v.Runs[0].ID))
	}
	if _, err := s.Continue(ctx, r.ID, unknown.ID, alice); err != nil {
		t.Fatal(err)
	}
	stopped := latest(t, s, r.ID)
	if stopped.State != Stopped || stopped.Items[0].State != Unknown {
		t.Fatalf("%s %+v", stopped.State, stopped.Items)
	}
	f.planning, f.sent = nil, nil
	if _, err := s.Continue(ctx, r.ID, stopped.ID, alice); err != nil {
		t.Fatal(err)
	}
	if next := latest(t, s, r.ID); next.State != Blocked || next.Items[0].State != Refused || next.Items[0].Reason != unresolved || len(f.sent) != 0 {
		t.Fatalf("%s %+v sent %v", next.State, next.Items, f.sent)
	}
}

func TestContinueIsWhatIsLeft(t *testing.T) {
	f := &fake{apply: map[string]State{"restart b": Failed}}
	s, _ := open(t, f)
	r := save(t, s, step(Stop, "", "a"), step(Restart, "", "b", "c"), step(Start, "", "a"))
	ctx := context.Background()
	run := planned(t, s, r.ID)
	if _, err := s.Continue(ctx, r.ID, run.ID, alice); !errors.Is(err, ErrNotContinuable) {
		t.Errorf("continued a plan: %v", err)
	}
	must(t, s.Start(ctx, r.ID, run.ID, alice, yes))
	failed := latest(t, s, r.ID)
	f.apply, f.sent, f.befores = nil, nil, nil
	if _, err := s.Continue(ctx, r.ID, failed.ID, alice); err != nil {
		t.Fatal(err)
	}
	next := latest(t, s, r.ID)
	if next.State != Planned || next.Continues != failed.ID || len(next.Items) != 3 {
		t.Fatalf("%s %+v", next.State, next.Items)
	}
	must(t, s.Start(ctx, r.ID, next.ID, alice, yes))
	if got := latest(t, s, r.ID); got.State != Done || !slices.Equal(f.sent, []string{"restart b", "restart c", "start a"}) {
		t.Fatalf("%s sent %v", got.State, f.sent)
	}
	// What the run before it stopped is still known to be stopped.
	if !f.befores[2].Stopped {
		t.Errorf("before: %+v", f.befores)
	}
	if _, err := s.Continue(ctx, r.ID, next.ID, alice); !errors.Is(err, ErrNotContinuable) {
		t.Errorf("continued a done run: %v", err)
	}
	if _, err := s.Continue(ctx, r.ID, "run_none", alice); !errors.Is(err, ErrNoRun) {
		t.Errorf("no run: %v", err)
	}
	// Not a run of the routine as it no longer is.
	r.Steps = r.Steps[:2]
	if _, err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Continue(ctx, r.ID, failed.ID, alice); !errors.Is(err, ErrChanged) {
		t.Errorf("continued a changed routine: %v", err)
	}
}

func TestAnUnknownOutcomeIsContinuedOnlyWithAnAnswer(t *testing.T) {
	f := &fake{apply: map[string]State{"restart a": Unknown}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, "", "a", "b"))
	ctx := context.Background()
	unknown := started(t, s, r.ID)
	f.apply = nil
	if _, err := s.Continue(ctx, r.ID, unknown.ID, alice); err != nil {
		t.Fatal(err)
	}
	next := latest(t, s, r.ID)
	if next.State != Blocked || next.Items[0].State != Refused || next.Items[0].Reason != unresolved {
		t.Fatalf("%s %+v", next.State, next.Items)
	}
	// Its record has an answer now: the item is done with, and what is left runs.
	f.outcome = Succeeded
	if _, err := s.Continue(ctx, r.ID, unknown.ID, alice); err != nil {
		t.Fatal(err)
	}
	if next = latest(t, s, r.ID); next.State != Planned || len(next.Items) != 1 || next.Items[0].ID != "b" {
		t.Fatalf("%s %+v", next.State, next.Items)
	}
}

// At each point of a send, for a run started by hand and one of a schedule:
// Brine stops there, opens what is written and goes on.
func TestNothingIsSentTwiceAfterARestart(t *testing.T) {
	for _, cause := range []Cause{ByPerson, BySchedule} {
		for _, point := range []string{"entry a", "named a", "sent a", "entry b", "named b", "sent b", "end"} {
			t.Run(string(cause)+" "+point, func(t *testing.T) {
				f := &fake{world: map[string]bool{}}
				s, path := open(t, f)
				now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
				s.now = func() time.Time { return now }
				r, err := s.Save(Routine{Name: "n", Steps: []Step{step(Restart, "", "a", "b")}, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}})
				must(t, err)
				var file []byte
				var world map[string]bool
				var sent []string
				keep := func() {
					file, err = os.ReadFile(path)
					must(t, err)
					world, sent = maps.Clone(f.world), slices.Clone(f.sent)
				}
				f.at = func(p string, it Item) {
					if p+" "+string(it.ID) == point {
						keep()
					}
				}
				if cause == ByPerson {
					started(t, s, r.ID)
				} else {
					now = now.Add(2 * time.Hour)
					s.due(context.Background())
					s.Wait()
				}
				if point == "end" {
					// Every item is written down, and the end of the run is not.
					keep()
					file = bytes.Replace(file, []byte(`"state":"done"`), []byte(`"state":"running"`), 1)
				}
				if file == nil {
					t.Fatal("the point was not reached")
				}
				must(t, os.WriteFile(path, file, 0o600))
				f.at, f.world, f.sent, f.ran = nil, world, sent, nil
				again := Open(path, f)
				t.Cleanup(func() { again.Stop(); again.Wait() })
				again.Resume(context.Background())
				got := latest(t, again, r.ID)
				if got.State != Done || !slices.Equal(states(got), []State{Succeeded, Succeeded}) {
					t.Fatalf("%s %v", got.State, states(got))
				}
				if !slices.Equal(f.sent, []string{"restart a", "restart b"}) {
					t.Errorf("sent %v", f.sent)
				}
				for _, how := range f.ran {
					if (how == "schedule") != (cause == BySchedule) {
						t.Errorf("a %s run went on by %s", cause, how)
					}
				}
			})
		}
	}
}

func TestWhatDoesNotGoOnAfterARestart(t *testing.T) {
	// The file as it was while the first item was in flight.
	stopped := func(t *testing.T, f *fake) (*Service, string) {
		s, path := open(t, f)
		r := save(t, s, step(Restart, GoOn, "a", "b"))
		run := planned(t, s, r.ID)
		var later []byte
		f.during = func() {
			if later == nil {
				later, _ = os.ReadFile(path)
			}
		}
		must(t, s.Start(context.Background(), r.ID, run.ID, alice, yes))
		s.Wait()
		must(t, os.WriteFile(path, later, 0o600))
		f.during, f.sent = nil, nil
		again := Open(path, f)
		t.Cleanup(func() { again.Stop(); again.Wait() })
		return again, r.ID
	}
	t.Run("who started it may no longer", func(t *testing.T) {
		f := &fake{gone: true}
		s, id := stopped(t, f)
		s.Resume(context.Background())
		got := latest(t, s, id)
		if got.State != Interrupted || got.Reason != "not_allowed" || len(f.sent) != 0 {
			t.Fatalf("%s %s sent %v", got.State, got.Reason, f.sent)
		}
	})
	t.Run("a person stops it before it goes on", func(t *testing.T) {
		f := &fake{}
		s, id := stopped(t, f)
		must(t, s.Halt(id, latest(t, s, id).ID))
		s.Resume(context.Background())
		if got := latest(t, s, id); got.State != Stopped || len(f.sent) != 0 {
			t.Fatalf("%s sent %v", got.State, f.sent)
		}
	})
	t.Run("an outcome that cannot be told", func(t *testing.T) {
		f := &fake{outcome: Unknown}
		s, id := stopped(t, f)
		s.Resume(context.Background())
		got := latest(t, s, id)
		if got.State != Failed || !slices.Equal(states(got), []State{Unknown, Succeeded}) || !slices.Equal(f.sent, []string{"restart b"}) {
			t.Fatalf("%s %v sent %v", got.State, states(got), f.sent)
		}
	})
	t.Run("one that was planning", func(t *testing.T) {
		f := &fake{}
		s, path := open(t, f)
		r := save(t, s, step(Restart, "", "a"))
		var during []byte
		f.planning = func(Item) { during, _ = os.ReadFile(path) }
		planned(t, s, r.ID)
		must(t, os.WriteFile(path, during, 0o600))
		again := Open(path, f)
		again.Resume(context.Background())
		if got := latest(t, again, r.ID); got.State != Interrupted || len(f.sent) != 0 {
			t.Fatalf("%s sent %v", got.State, f.sent)
		}
	})
}

func TestBrineStopsWithAnItemInFlight(t *testing.T) {
	f := &fake{apply: map[string]State{"restart a": Running}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, GoOn, "a", "b"))
	if run := started(t, s, r.ID); run.State != Failed || !slices.Equal(states(run), []State{Unknown, Succeeded}) {
		t.Errorf("no final answer: %s %v", run.State, states(run))
	}
	run := planned(t, s, r.ID)
	f.during = s.Stop
	must(t, s.Start(context.Background(), r.ID, run.ID, alice, yes))
	s.Wait()
	all, _ := s.List()
	if run := all[0].Runs[0]; run.State != Running || !slices.Equal(states(run), []State{Running, Planned}) || !run.Ended.IsZero() {
		t.Errorf("stopping: %s %v", run.State, states(run))
	}
	if _, err := s.Plan(context.Background(), r.ID, alice); !errors.Is(err, errStopping) {
		t.Errorf("planned while stopping: %v", err)
	}
}

func TestNothingIsSentThatCouldNotBeWrittenDown(t *testing.T) {
	f := &fake{}
	s, path := open(t, f)
	r := save(t, s, step(Restart, GoOn, "a", "b"))
	run := planned(t, s, r.ID)
	f.during = func() { os.RemoveAll(filepath.Dir(path)) }
	ctx := context.Background()
	must(t, s.Start(ctx, r.ID, run.ID, alice, yes))
	run = latest(t, s, r.ID)
	if run.State != Failed || run.Reason != "not_recorded" || !slices.Equal(states(run), []State{Succeeded, NotRun}) || len(f.sent) != 1 {
		t.Fatalf("%s %s %v sent %v", run.State, run.Reason, states(run), f.sent)
	}
	before, _ := s.List()
	changed := r
	changed.Name = "other"
	_, change := s.Save(changed)
	_, add := s.Save(Routine{Name: "new", Steps: r.Steps})
	_, plan := s.Plan(ctx, r.ID, alice)
	for name, err := range map[string]error{"change": change, "add": add, "plan": plan, "delete": s.Delete(r.ID, r.Version)} {
		if !errors.Is(err, errStorage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after, _ := s.List(); !reflect.DeepEqual(after, before) {
		t.Errorf("refused changes stayed: %+v", after)
	}
}

func TestUnreadableRoutinesAreNotTakenForNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routines.json")
	must(t, os.WriteFile(path, []byte("{broken"), 0o600))
	s := Open(path, &fake{})
	s.Fix(func() []Routine { return nil })
	if _, err := s.List(); err == nil {
		t.Error("list succeeded")
	}
	if _, err := s.Save(Routine{Name: "n", Steps: []Step{step(Stop, "", "a")}}); err == nil {
		t.Error("save succeeded")
	}
	s.due(context.Background())
	if data, _ := os.ReadFile(path); string(data) != "{broken" {
		t.Errorf("the file was overwritten: %s", data)
	}
}

func TestWhatCannotBeSaved(t *testing.T) {
	s, _ := open(t, &fake{})
	one := []Step{step(Stop, "", "a")}
	many := make([]string, MaxTargets+1)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	jobless, jobbed := step(Job, "", "a"), step(Stop, "", "a")
	jobless.On[0].Job, jobbed.On[0].Job = "", "copy"
	for name, in := range map[string]Routine{
		"no name":         {Steps: one},
		"a line break":    {Name: "a\nb", Steps: one},
		"no steps":        {Name: "n"},
		"too many steps":  {Name: "n", Steps: make([]Step, MaxSteps+1)},
		"action":          {Name: "n", Steps: []Step{step("down", "", "a")}},
		"what follows":    {Name: "n", Steps: []Step{step(Stop, "retry", "a")}},
		"no stacks":       {Name: "n", Steps: []Step{step(Stop, "")}},
		"too many stacks": {Name: "n", Steps: []Step{step(Stop, "", many...)}},
		"twice in a step": {Name: "n", Steps: []Step{step(Stop, "", "a", "a")}},
		"no job":          {Name: "n", Steps: []Step{jobless}},
		"a job elsewhere": {Name: "n", Steps: []Step{jobbed}},
		"deployed twice":  {Name: "n", Steps: []Step{step(Deploy, "", "a"), step(Update, "", "a")}},
		"bad zone":        {Name: "n", Steps: one, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "Nowhere/Town"}},
	} {
		var invalid Invalid
		if _, err := s.Save(in); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A stack may be in steps of other kinds.
	first := save(t, s, step(Stop, "", "a"), step(Backup, "", "a"), step(Update, "", "a"), step(Start, "", "a"))
	if first.Steps[0].OnFailure != StopHere {
		t.Errorf("what follows is left out: %+v", first.Steps[0])
	}
	var invalid Invalid
	if _, err := s.Save(Routine{Name: first.Name, Steps: one}); !errors.As(err, &invalid) {
		t.Errorf("a second of the name: %v", err)
	}
	for range history {
		s.all[0].begin(Done, ByPerson, time.Now())
	}
	for i := 1; i < MaxRoutines; i++ {
		s.all = append(s.all, &saved{Routine: Routine{ID: strconv.Itoa(i), Name: strconv.Itoa(i)}})
	}
	if _, err := s.Save(Routine{Name: "one more", Steps: one}); !errors.Is(err, ErrFull) {
		t.Errorf("over the bound: %v", err)
	}
	stale := first
	stale.Version = 7
	if _, err := s.Save(stale); !errors.Is(err, ErrChanged) {
		t.Errorf("stale save: %v", err)
	}
	if err := s.Delete(first.ID, 7); !errors.Is(err, ErrChanged) {
		t.Errorf("stale delete: %v", err)
	}
	planned(t, s, first.ID)
	if v, _ := s.Get(context.Background(), first.ID); len(v.Runs) != history {
		t.Errorf("kept %d runs", len(v.Runs))
	}
}

func TestScheduledTimes(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	r, err := s.Save(Routine{Name: "n", Steps: []Step{step(Stop, "", "a")}, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}})
	must(t, err)
	due := func(at time.Time) {
		now = at
		s.due(context.Background())
		s.Wait()
	}
	count := func() int {
		v, _ := s.Get(context.Background(), r.ID)
		return len(v.Runs)
	}

	due(now.Add(time.Hour))
	if count() != 0 {
		t.Fatal("ran before its time")
	}
	due(time.Date(2030, 1, 1, 2, 30, 0, 0, time.UTC))
	due(time.Date(2030, 1, 1, 2, 31, 0, 0, time.UTC))
	if run := latest(t, s, r.ID); count() != 1 || run.State != Done || run.Cause != BySchedule || len(f.sent) != 1 {
		t.Fatalf("once a day: %d %+v sent %v", count(), run, f.sent)
	}
	due(time.Date(2030, 1, 2, 3, 1, 0, 0, time.UTC))
	if run := latest(t, s, r.ID); run.State != Skipped || run.Reason != "schedule_missed" || len(f.sent) != 1 || !slices.Equal(f.missed, []string{"schedule_missed"}) {
		t.Fatalf("over an hour late: %+v %v", run, f.missed)
	}
	f.during = func() {
		f.during = nil
		now = now.Add(24 * time.Hour)
		s.due(context.Background())
	}
	due(time.Date(2030, 1, 3, 2, 0, 0, 0, time.UTC))
	if v, _ := s.Get(context.Background(), r.ID); v.Runs[0].Reason != "schedule_busy" || v.Runs[1].State != Done || len(f.sent) != 2 || f.missed[1] != "schedule_busy" {
		t.Fatalf("a second while one runs: %+v %v", v.Runs[:2], f.missed)
	}
}

func TestAWeeklyScheduleStartsOnItsDay(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) // a Tuesday
	s.now = func() time.Time { return now }
	r, err := s.Save(Routine{Name: "n", Steps: []Step{step(Stop, "", "a")}, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC", Day: "thu"}})
	must(t, err)
	for day := 1; day <= 10; day++ {
		now = time.Date(2030, 1, day, 2, 0, 0, 0, time.UTC)
		s.due(context.Background())
		s.Wait()
	}
	v, _ := s.Get(context.Background(), r.ID)
	if len(v.Runs) != 2 || v.Runs[0].At.Day() != 10 || v.Runs[1].At.Day() != 3 || len(f.missed) != 0 {
		t.Fatalf("%+v %v", v.Runs, f.missed)
	}
}

func TestTheSettingsFilesRoutines(t *testing.T) {
	f := &fake{}
	s, path := open(t, f)
	own := save(t, s, step(Stop, "", "a"))
	file := []Routine{{ID: "rtn_file", Name: "nightly", Steps: []Step{step(Restart, "", "a")}, Version: 5}}
	s.Fix(func() []Routine { return file })
	ctx := context.Background()

	all, err := s.List()
	if err != nil || len(all) != 1 || all[0].ID != "rtn_file" || !all[0].FromFile {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := s.Get(ctx, own.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the saved one of its name: %v", err)
	}
	if _, err := s.Save(all[0].Routine); !errors.Is(err, settingsfile.ErrSet) {
		t.Errorf("changed: %v", err)
	}
	if _, err := s.Save(Routine{Name: "nightly", Steps: file[0].Steps}); !errors.Is(err, settingsfile.ErrSet) {
		t.Errorf("added: %v", err)
	}
	if err := s.Delete("rtn_file", 5); !errors.Is(err, settingsfile.ErrSet) {
		t.Errorf("deleted: %v", err)
	}

	// A review is not started once the file says something else.
	run := planned(t, s, "rtn_file")
	file = []Routine{{ID: "rtn_file", Name: "nightly", Steps: []Step{step(Restart, "", "a", "b")}, Version: 6}}
	if err := s.Start(ctx, "rtn_file", run.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("started: %v", err)
	}
	// Its runs are kept, until the file no longer has it.
	if got := Open(path, f); len(got.all) != 2 {
		t.Errorf("kept: %d", len(got.all))
	}
	file = nil
	if all, err = s.List(); err != nil || len(all) != 1 || all[0].ID != own.ID {
		t.Fatalf("without it: %+v %v", all, err)
	}
}

// A routine of the settings file takes the place of a saved one of its name,
// whose run nobody can then see or stop: it is not left running.
func TestARunOfAHiddenRoutineIsInterrupted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	file := []Routine{{ID: "rtn_file", Name: "nightly", Steps: []Step{step(Restart, "", "a")}, Version: 5}}
	for name, restart := range map[string]bool{"as Brine goes on after a restart": true, "while it runs": false} {
		f := &fake{world: map[string]bool{}}
		s, path := open(t, f)
		var fixed []Routine
		s.Fix(func() []Routine { return fixed })
		r := save(t, s, step(Restart, "", "a", "b"))
		// What the first item is doing when the file gets the name.
		f.during = func() {
			f.during = nil
			if restart {
				s.Stop()
			} else {
				fixed = file
			}
		}
		run := planned(t, s, r.ID)
		must(t, s.Start(ctx, r.ID, run.ID, alice, yes))
		s.Wait()
		if restart {
			s = Open(path, f)
			s.Fix(func() []Routine { return fixed })
			fixed = file
			s.Resume(ctx)
			s.Wait()
		}
		if _, err := s.Get(ctx, r.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: not hidden: %v", name, err)
		}
		fixed = nil
		got := latest(t, s, r.ID)
		if got.State != Interrupted || got.Items[1].State != NotRun || len(f.sent) != 1 {
			t.Errorf("%s: %s %v sent=%v", name, got.State, states(got), f.sent)
		}
		if _, err := s.Plan(ctx, r.ID, alice); err != nil {
			t.Errorf("%s: it cannot run again: %v", name, err)
		}
		s.Wait()
	}
}

// A run that ended while nothing could be written is not gone on with after a
// restart: its end is written once it can be, or as Brine stops.
func TestTheEndOfARunIsWrittenOnceItCanBe(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		pause time.Duration
		stop  bool
	}{"it is tried again": {time.Millisecond, false}, "as Brine stops": {time.Hour, true}} {
		f := &fake{}
		s, path := open(t, f)
		s.pause = c.pause
		r := save(t, s, step(Restart, GoOn, "a", "b"))
		run := planned(t, s, r.ID)
		dir := filepath.Dir(path)
		f.during = func() { f.during = nil; must(t, os.Rename(dir, dir+".gone")) }
		must(t, s.Start(context.Background(), r.ID, run.ID, alice, yes))
		s.Wait()
		must(t, os.Rename(dir+".gone", dir))
		if c.stop {
			s.Stop()
		}
		ended := func() bool {
			data, err := os.ReadFile(path)
			must(t, err)
			return !bytes.Contains(data, []byte(`"state":"running"`))
		}
		for deadline := time.Now().Add(5 * time.Second); !ended(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the end is not written", name)
			}
		}
		again := Open(path, f)
		t.Cleanup(func() { again.Stop(); again.Wait() })
		again.Resume(context.Background())
		if got := latest(t, again, r.ID); got.State != Failed || got.Reason != "not_recorded" || len(f.sent) != 1 {
			t.Errorf("%s: %s %s sent %v", name, got.State, got.Reason, f.sent)
		}
	}
}

// After a restart a run goes on only if Brine was away for at most an hour,
// counted from the newest time in the run. One that asks waits however long.
func TestARunGoesOnAfterARestartWithinTheHour(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		later  time.Duration
		cause  Cause
		then   string
		want   State
		reason string
		sends  int
	}{
		"within the hour":        {time.Hour, ByPerson, "", Done, "", 2},
		"later":                  {time.Hour + time.Second, ByPerson, "", Interrupted, away, 1},
		"a webhook's, later":     {2 * time.Hour, ByWebhook, "", Interrupted, away, 1},
		"one that was stopped":   {2 * time.Hour, ByPerson, "stop", Stopped, "", 1},
		"one that asks, by then": {720 * time.Hour, ByPerson, "ask", Asking, "", 1},
	} {
		f := &fake{world: map[string]bool{}}
		s, path := open(t, f)
		now := start
		s.now = func() time.Time { return now }
		then := ""
		if c.then == "ask" {
			then, f.apply = Ask, map[string]State{"restart a": Failed}
		}
		r := save(t, s, step(Restart, then, "a", "b"))
		// The file as Brine leaves it while the first item is in flight.
		var file []byte
		f.at = func(point string, it Item) {
			if point == "sent" && it.ID == "a" && c.then != "ask" {
				f.at = nil
				if c.then == "stop" {
					must(t, s.Halt(r.ID, s.all[0].Runs[0].ID))
				}
				file, _ = os.ReadFile(path)
			}
		}
		if c.cause == ByWebhook {
			_, err := s.Webhook(r.ID)
			must(t, err)
			s.Wait()
		} else {
			started(t, s, r.ID)
		}
		if file != nil {
			must(t, os.WriteFile(path, file, 0o600))
		}
		sent := 1
		f.sent = f.sent[:sent]
		maps.DeleteFunc(f.world, func(id string, _ bool) bool { return id != "id-restart a" })
		again := Open(path, f)
		t.Cleanup(func() { again.Stop(); again.Wait() })
		again.now = func() time.Time { return start.Add(c.later) }
		f.outcome = Succeeded
		if c.then == "ask" {
			f.outcome = ""
		}
		again.Resume(ctx)
		got := latest(t, again, r.ID)
		if got.State != c.want || got.Reason != c.reason || len(f.sent) != c.sends {
			t.Errorf("%s: %s %q %v sent %v", name, got.State, got.Reason, states(got), f.sent)
		}
		// What was under way is read, and what is left can be continued.
		if c.want == Interrupted {
			if !slices.Equal(states(got), []State{Succeeded, NotRun}) {
				t.Errorf("%s: %v", name, states(got))
			}
			if next, err := again.Continue(ctx, r.ID, got.ID, alice); err != nil || len(next.Items) != 1 {
				t.Errorf("%s: continue %+v %v", name, next.Items, err)
			}
			again.Wait()
		}
	}
}
