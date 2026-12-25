package runs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/umayr/brine/internal/webhooks"
)

// fake answers each stack's step with the state named for it, and records what
// was sent.
type fake struct {
	plan, apply map[string]string
	sent        []string
	missed      []string
	during      func()
}

func (f *fake) step(states map[string]string, stack, fallback string) Step {
	state := states[stack]
	if state == "" {
		state = fallback
	}
	return Step{Stack: stack, State: state}
}

func (f *fake) Plan(_ context.Context, _ Person, _ string, m Member) Step {
	return f.step(f.plan, m.Stack, Planned)
}

func (f *fake) Apply(_ context.Context, _ Person, _ string, m Member, _ Step, sent func(string)) Step {
	f.sent = append(f.sent, m.Stack)
	sent("id-" + m.Stack)
	if f.during != nil {
		f.during()
	}
	step := f.step(f.apply, m.Stack, Succeeded)
	step.RequestID = "id-" + m.Stack
	return step
}

func (f *fake) Schedule(_ context.Context, _ Run, m Member, sent func(string)) Step {
	return f.Apply(context.Background(), Person{}, "", m, Step{}, sent)
}

func (f *fake) Outcome(_ context.Context, s Step) Step {
	s.State = Succeeded
	return s
}

func (f *fake) CanSchedule() bool { return true }

func (f *fake) Missed(_ context.Context, _ Run, reason string) { f.missed = append(f.missed, reason) }

var alice = Person{By: "user:alice", Name: "alice"}

func open(t *testing.T, f *fake) (*Service, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runs.json")
	s := Open(path, f)
	t.Cleanup(func() { s.Stop(); s.Wait() })
	return s, path
}

func save(t *testing.T, s *Service, in Run, stacks ...string) Run {
	t.Helper()
	for _, name := range stacks {
		in.Stacks = append(in.Stacks, Member{Stack: name, StackID: "id:" + name})
	}
	if in.Name == "" {
		in.Name = "nightly"
	}
	if in.Action == "" {
		in.Action = Restart
	}
	run, err := s.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func latest(t *testing.T, s *Service, id string) Execution {
	t.Helper()
	v, err := s.Get(context.Background(), id)
	if err != nil || len(v.Executions) == 0 {
		t.Fatalf("get %v %+v", err, v)
	}
	return v.Executions[0]
}

func states(e Execution) []string {
	var out []string
	for _, st := range e.Steps {
		out = append(out, st.State)
	}
	return out
}

func planned(t *testing.T, s *Service, id string) Execution {
	t.Helper()
	if _, err := s.Plan(context.Background(), id, alice); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	return latest(t, s, id)
}

func yes() bool { return true }

func TestARunGoesInOrderAndStopsAtTheFirstStepThatDidNotSucceed(t *testing.T) {
	for _, end := range []string{Failed, Refused, Waiting, Unknown} {
		f := &fake{apply: map[string]string{"b": end}}
		s, _ := open(t, f)
		run := save(t, s, Run{}, "a", "b", "c")
		e := planned(t, s, run.ID)
		if e.State != Planned || len(f.sent) != 0 {
			t.Fatalf("plan: %s, sent %v", e.State, f.sent)
		}
		if err := s.Start(context.Background(), run.ID, e.ID, alice, yes); err != nil {
			t.Fatal(err)
		}
		s.Wait()
		e = latest(t, s, run.ID)
		if want := []string{Succeeded, end, NotRun}; e.State != Stopped || !slices.Equal(states(e), want) {
			t.Errorf("%s: %s %v, want %v", end, e.State, states(e), want)
		}
		if !slices.Equal(f.sent, []string{"a", "b"}) || e.Steps[1].State != end {
			t.Errorf("%s: sent %v", end, f.sent)
		}
	}
}

func TestOnlyAFreshPlanByTheSamePersonStarts(t *testing.T) {
	f := &fake{plan: map[string]string{"b": Refused}}
	s, _ := open(t, f)
	run := save(t, s, Run{}, "a", "b")
	ctx := context.Background()

	e := planned(t, s, run.ID)
	if e.State != Blocked || !errors.Is(s.Start(ctx, run.ID, e.ID, alice, yes), ErrNotPlanned) {
		t.Fatalf("a blocked plan started: %s", e.State)
	}
	f.plan = map[string]string{"b": UpToDate}
	e = planned(t, s, run.ID)
	if err := s.Start(ctx, run.ID, e.ID, Person{By: "user:bob"}, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("another person's plan: %v", err)
	}
	run.Stacks = run.Stacks[:1]
	if _, err := s.Save(run); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, run.ID, e.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("plan of the run before it changed: %v", err)
	}
	e = planned(t, s, run.ID)
	if err := s.Start(ctx, run.ID, e.ID, alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if err := s.Start(ctx, run.ID, e.ID, alice, yes); !errors.Is(err, ErrNotPlanned) {
		t.Errorf("a finished execution started again: %v", err)
	}
}

func TestRoleIsAskedBeforeEveryStep(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	run := save(t, s, Run{}, "a", "b")
	e := planned(t, s, run.ID)
	may := true
	f.during = func() { may = false }
	if err := s.Start(context.Background(), run.ID, e.ID, alice, func() bool { return may }); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	e = latest(t, s, run.ID)
	if e.Steps[1].State != Refused || e.Steps[1].Reason != "not_allowed" || !slices.Equal(f.sent, []string{"a"}) {
		t.Fatalf("%+v sent %v", e.Steps, f.sent)
	}
}

func TestARestartInterruptsAndNeverGoesOn(t *testing.T) {
	f := &fake{}
	s, path := open(t, f)
	run := save(t, s, Run{}, "a", "b")
	e := planned(t, s, run.ID)
	var later []byte
	f.during = func() {
		if later == nil {
			later, _ = os.ReadFile(path)
		}
	}
	if err := s.Start(context.Background(), run.ID, e.ID, alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	// The file as it was while the first step was in flight: its request is
	// asked how it ended, and the second is never sent.
	if err := os.WriteFile(path, later, 0o600); err != nil {
		t.Fatal(err)
	}
	f.sent = nil
	again := Open(path, f)
	got := latest(t, again, run.ID)
	again.Wait()
	if want := []string{Succeeded, NotRun}; got.State != Interrupted || !slices.Equal(states(got), want) || len(f.sent) != 0 {
		t.Fatalf("%s %v sent %v", got.State, states(got), f.sent)
	}
}

func TestBrineStopsWithAStepInFlight(t *testing.T) {
	f := &fake{apply: map[string]string{"a": Running}}
	s, _ := open(t, f)
	run := save(t, s, Run{}, "a", "b")
	e := planned(t, s, run.ID)
	if err := s.Start(context.Background(), run.ID, e.ID, alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if e := latest(t, s, run.ID); e.State != Stopped || !slices.Equal(states(e), []string{Unknown, NotRun}) {
		t.Errorf("no final answer: %s %v", e.State, states(e))
	}
	e = planned(t, s, run.ID)
	f.during = s.Stop
	if err := s.Start(context.Background(), run.ID, e.ID, alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	all, _ := s.List()
	if e := all[0].Executions[0]; e.State != Interrupted || !slices.Equal(states(e), []string{Running, NotRun}) || e.Ended.IsZero() {
		t.Errorf("stopping: %s %v", e.State, states(e))
	}
	if e := latest(t, s, run.ID); e.Steps[0].State != Succeeded {
		t.Errorf("its request was not asked: %v", states(e))
	}
	if _, err := s.Plan(context.Background(), run.ID, alice); !errors.Is(err, errStopping) {
		t.Errorf("planned while stopping: %v", err)
	}
}

func TestNothingIsSentThatCouldNotBeWrittenDown(t *testing.T) {
	f := &fake{}
	s, path := open(t, f)
	run := save(t, s, Run{}, "a", "b")
	e := planned(t, s, run.ID)
	f.during = func() { os.RemoveAll(filepath.Dir(path)) }
	ctx := context.Background()
	if err := s.Start(ctx, run.ID, e.ID, alice, yes); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	e = latest(t, s, run.ID)
	if e.State != Stopped || e.Reason != "not_recorded" || !slices.Equal(states(e), []string{Succeeded, NotRun}) || !slices.Equal(f.sent, []string{"a"}) {
		t.Fatalf("%s %s %v sent %v", e.State, e.Reason, states(e), f.sent)
	}
	before, _ := s.List()
	changed := run
	changed.Name = "other"
	_, change := s.Save(changed)
	_, add := s.Save(Run{Name: "new", Action: Restart, Stacks: run.Stacks})
	_, plan := s.Plan(ctx, run.ID, alice)
	for name, err := range map[string]error{"change": change, "add": add, "plan": plan, "delete": s.Delete(run.ID, run.Version)} {
		if !errors.Is(err, errStorage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after, _ := s.List(); !reflect.DeepEqual(after, before) {
		t.Errorf("refused changes stayed: %+v", after)
	}
}

// kept is a file as v0.40.0 writes it.
const kept = `[{"run":{"id":"run_1","name":"nightly","action":"backup","stacks":[{"stack":"a","stack_id":"id:a","target_id":"local"}],"schedule":{"at":"02:00","zone":"UTC"},"version":2,"updated_at":"2030-01-01T00:00:00Z"},"slot":"2030-01-02",` +
	`"executions":[{"id":"exec_2","run_version":2,"action":"backup","scheduled":true,"at":"2030-01-02T02:00:00Z","ended":"2030-01-02T02:01:00Z","state":"stopped","steps":[{"stack":"a","host":"edge","state":"failed","reason":"execution_failed","words":"w","request_id":"req_1","changes":["run job backup"],"crashed":true,"job":"backup","grant":3}]},` +
	`{"id":"exec_1","run_version":1,"action":"backup","person":{"By":"user:alice","Name":"alice","Via":"cookie","Below":"deployer"},"at":"2030-01-01T01:00:00Z","state":"planned","steps":[{"stack":"a","state":"planned"}]}]}]`

func TestTheFileIsAsV0400HasIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.json")
	if err := os.WriteFile(path, []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(path, &fake{})
	if err := s.write(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != kept {
		t.Errorf("written again as\n%s", got)
	}
}

func TestUnreadableRunsAreNotTakenForNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(path, &fake{})
	if _, err := s.List(); err == nil {
		t.Error("list succeeded")
	}
	if _, err := s.Save(Run{Name: "n", Action: Restart, Stacks: []Member{{Stack: "a"}}}); err == nil {
		t.Error("save succeeded")
	}
	if data, _ := os.ReadFile(path); string(data) != "{broken" {
		t.Errorf("the file was overwritten: %s", data)
	}
}

func TestSaveBoundsAndVersions(t *testing.T) {
	s, _ := open(t, &fake{})
	member := []Member{{Stack: "a"}}
	for name, in := range map[string]Run{
		"no name":   {Action: Restart, Stacks: member},
		"action":    {Name: "n", Action: "down", Stacks: member},
		"no stacks": {Name: "n", Action: Restart},
		"too many":  {Name: "n", Action: Restart, Stacks: make([]Member, MaxStacks+1)},
		"twice":     {Name: "n", Action: Restart, Stacks: []Member{{Stack: "a"}, {Stack: "a"}}},
		"bad zone":  {Name: "n", Action: Restart, Stacks: member, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "Nowhere/Town"}},
	} {
		var invalid Invalid
		if _, err := s.Save(in); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	first := save(t, s, Run{Name: "0"}, "a")
	for i := 1; i < MaxRuns; i++ {
		save(t, s, Run{Name: strconv.Itoa(i)}, "a")
	}
	if _, err := s.Save(Run{Name: "one more", Action: Restart, Stacks: member}); !errors.Is(err, ErrFull) {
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
	for range history + 2 {
		e := planned(t, s, first.ID)
		if err := s.Start(context.Background(), first.ID, e.ID, alice, yes); err != nil {
			t.Fatal(err)
		}
		s.Wait()
	}
	if v, _ := s.Get(context.Background(), first.ID); len(v.Executions) != history {
		t.Errorf("kept %d executions", len(v.Executions))
	}
}

func TestScheduledTimes(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	run := save(t, s, Run{Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}}, "a")
	due := func(at time.Time) {
		now = at
		s.due(context.Background())
		s.Wait()
	}
	count := func() int {
		v, _ := s.Get(context.Background(), run.ID)
		return len(v.Executions)
	}

	due(now.Add(time.Hour))
	if count() != 0 {
		t.Fatal("ran before its time")
	}
	due(time.Date(2030, 1, 1, 2, 30, 0, 0, time.UTC))
	due(time.Date(2030, 1, 1, 2, 31, 0, 0, time.UTC))
	if e := latest(t, s, run.ID); count() != 1 || e.State != Done || !e.Scheduled || len(f.sent) != 1 {
		t.Fatalf("once a day: %d %+v sent %v", count(), e, f.sent)
	}
	due(time.Date(2030, 1, 2, 3, 1, 0, 0, time.UTC))
	if e := latest(t, s, run.ID); e.State != Skipped || e.Reason != "schedule_missed" || len(f.sent) != 1 || !slices.Equal(f.missed, []string{"schedule_missed"}) {
		t.Fatalf("over an hour late: %+v %v", e, f.missed)
	}
	f.during = func() {
		f.during = nil
		now = now.Add(24 * time.Hour)
		s.due(context.Background())
	}
	due(time.Date(2030, 1, 3, 2, 0, 0, 0, time.UTC))
	if v, _ := s.Get(context.Background(), run.ID); v.Executions[0].Reason != "schedule_busy" || v.Executions[1].State != Done || len(f.sent) != 2 || f.missed[1] != "schedule_busy" {
		t.Fatalf("a second while one runs: %+v %v", v.Executions[:2], f.missed)
	}
}

func TestAStopGoesThroughItsStacksFromTheLast(t *testing.T) {
	f := &fake{apply: map[string]string{"b": Failed}}
	s, _ := open(t, f)
	run := save(t, s, Run{Action: Stop}, "a", "b", "c")
	plan, err := s.Plan(context.Background(), run.ID, alice)
	if err != nil {
		t.Fatal(err)
	}
	s.Wait()
	if err := s.Start(context.Background(), run.ID, plan.ID, alice, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	e := latest(t, s, run.ID)
	if !slices.Equal(f.sent, []string{"c", "b"}) || e.Steps[2].Stack != "a" || e.Steps[2].State != NotRun {
		t.Fatalf("sent %v, steps %+v", f.sent, e.Steps)
	}
}
