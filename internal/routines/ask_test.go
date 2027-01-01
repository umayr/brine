package routines

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/webhooks"
)

var bob = Person{By: "user:bob", Name: "bob"}

// asking is a run of restarts of a, b and c whose second did not succeed.
func asking(t *testing.T, f *fake, end State) (*Service, Routine, Run) {
	t.Helper()
	f.apply = map[string]State{"restart b": end}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, Ask, "a", "b", "c"))
	run := started(t, s, r.ID)
	if run.State != Asking || run.Question != (Question{Number: 1, Item: 1}) || !slices.Equal(states(run), []State{Succeeded, end, Planned}) {
		t.Fatalf("%s %+v %v", run.State, run.Question, states(run))
	}
	return s, r, run
}

func answer(s *Service, r Routine, run Run, q Question, with string) error {
	return s.Answer(context.Background(), r.ID, run.ID, q, with, bob, yes)
}

func TestAnAskingRunTakesOnlyAnAnswerToItsQuestion(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	sent := len(f.sent)
	if !slices.Equal(f.asked, []Question{run.Question}) {
		t.Errorf("asked %+v", f.asked)
	}
	_, plan := s.Plan(context.Background(), r.ID, alice)
	_, webhook := s.Webhook(r.ID)
	_, save := s.Save(r)
	for name, err := range map[string]error{"plan": plan, "webhook": webhook, "save": save, "delete": s.Delete(r.ID, r.Version)} {
		if !errors.Is(err, ErrActive) {
			t.Errorf("%s while it asks: %v", name, err)
		}
	}
	for name, q := range map[string]Question{"an older": {Number: 0, Item: 1}, "a later": {Number: 2, Item: 1}, "another item's": {Number: 1, Item: 0}, "no item's": {Number: 1, Item: 7}} {
		for _, with := range []string{Again, Skip, End} {
			if err := answer(s, r, run, q, with); !errors.Is(err, ErrNotAsked) {
				t.Errorf("%s question, %s: %v", name, with, err)
			}
		}
	}
	if err := answer(s, r, Run{ID: "run_none"}, run.Question, Skip); !errors.Is(err, ErrNoRun) {
		t.Errorf("no run: %v", err)
	}
	var invalid Invalid
	if err := answer(s, r, run, run.Question, "yes"); !errors.As(err, &invalid) {
		t.Errorf("no such answer: %v", err)
	}
	if got := latest(t, s, r.ID); got.State != Asking || len(f.sent) != sent {
		t.Fatalf("%s sent %v", got.State, f.sent)
	}
	must(t, answer(s, r, run, run.Question, Skip))
	if err := answer(s, r, run, run.Question, Skip); !errors.Is(err, ErrNotAsked) {
		t.Errorf("a second answer: %v", err)
	}
}

func TestSkipGoesOnAndTheRunFails(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	must(t, answer(s, r, run, run.Question, Skip))
	got := latest(t, s, r.ID)
	if got.State != Failed || !slices.Equal(states(got), []State{Succeeded, Failed, Succeeded}) || got.Person.By != bob.By {
		t.Fatalf("%s %v %+v", got.State, states(got), got.Person)
	}
	// What is left is sent as whoever answered.
	if want := []string{"apply alice", "apply alice", "apply bob"}; !slices.Equal(f.ran, want) {
		t.Errorf("ran %v", f.ran)
	}
}

func TestWhoeverAnswersIsAskedForTheRest(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	sent := len(f.sent)
	must(t, s.Answer(context.Background(), r.ID, run.ID, run.Question, Skip, bob, func() bool { return false }))
	got := latest(t, s, r.ID)
	if got.Items[2].State != Refused || got.Items[2].Reason != "not_allowed" || len(f.sent) != sent {
		t.Fatalf("%+v sent %v", got.Items[2], f.sent)
	}
}

func TestTryingAgain(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	must(t, answer(s, r, run, run.Question, Again))
	second := latest(t, s, r.ID)
	if second.State != Asking || second.Question != (Question{Number: 2, Item: 1}) {
		t.Fatalf("it asks again: %s %+v", second.State, second.Question)
	}
	// The same item, but the question before is answered.
	if err := answer(s, r, run, run.Question, End); !errors.Is(err, ErrNotAsked) {
		t.Errorf("the question before: %v", err)
	}
	f.apply = nil
	must(t, answer(s, r, second, second.Question, Again))
	if got := latest(t, s, r.ID); got.State != Done || !slices.Equal(states(got), []State{Succeeded, Succeeded, Succeeded}) {
		t.Fatalf("%s %v", got.State, states(got))
	}
	if want := []string{"restart a", "restart b", "restart b", "restart b", "restart c"}; !slices.Equal(f.sent, want) {
		t.Errorf("sent %v", f.sent)
	}
}

func TestWhatBecameOfItIsAskedBeforeTryingAgain(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Unknown)
	sent := len(f.sent)
	for name, c := range map[string]struct {
		now  State
		want error
	}{"still unknown": {Unknown, ErrStillUnknown}, "running": {Running, ErrStillRunning}} {
		f.outcome = c.now
		if err := answer(s, r, run, run.Question, Again); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := latest(t, s, r.ID); got.State != Asking || len(f.sent) != sent {
		t.Fatalf("%s sent %v", got.State, f.sent)
	}
	// It did happen: it is not sent again.
	f.outcome, f.apply = Succeeded, nil
	must(t, answer(s, r, run, run.Question, Again))
	got := latest(t, s, r.ID)
	if got.State != Done || !slices.Equal(f.sent[sent:], []string{"restart c"}) {
		t.Fatalf("%s sent %v", got.State, f.sent)
	}
}

func TestNothingMoreForAStackWhoseSkippedOutcomeIsUnknown(t *testing.T) {
	for _, end := range []State{Unknown, Waiting} {
		f := &fake{apply: map[string]State{"restart a": end}}
		s, _ := open(t, f)
		r := save(t, s, step(Restart, Ask, "a"), step(Stop, "", "a", "b"))
		run := started(t, s, r.ID)
		must(t, answer(s, r, run, run.Question, Skip))
		got := latest(t, s, r.ID)
		if got.State != Failed || !slices.Equal(states(got), []State{end, Refused, Succeeded}) || got.Items[1].Reason != unresolved {
			t.Errorf("%s: %s %+v", end, got.State, got.Items)
		}
	}
}

func TestStopEndsAnAskingRun(t *testing.T) {
	for name, stop := range map[string]func(*Service, Routine, Run) error{
		"the answer": func(s *Service, r Routine, run Run) error { return answer(s, r, run, run.Question, End) },
		"stop":       func(s *Service, r Routine, run Run) error { return s.Halt(r.ID, run.ID) },
	} {
		f := &fake{}
		s, r, run := asking(t, f, Failed)
		sent := len(f.sent)
		must(t, stop(s, r, run))
		got := latest(t, s, r.ID)
		if got.State != Stopped || !slices.Equal(states(got), []State{Succeeded, Failed, NotRun}) || len(f.sent) != sent || got.Ended.IsZero() {
			t.Errorf("%s: %s %v", name, got.State, states(got))
		}
		if !slices.Equal(f.discarded, []string{"review-restart c"}) {
			t.Errorf("%s: discarded %v", name, f.discarded)
		}
		if err := answer(s, r, run, run.Question, Skip); !errors.Is(err, ErrNotAsked) {
			t.Errorf("%s: an answer after: %v", name, err)
		}
	}
}

func TestAStoppedRunDoesNotAsk(t *testing.T) {
	f := &fake{apply: map[string]State{"restart a": Failed}}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, Ask, "a", "b"))
	run := planned(t, s, r.ID)
	f.during = func() { must(t, s.Halt(r.ID, run.ID)) }
	must(t, s.Start(context.Background(), r.ID, run.ID, alice, yes))
	if got := latest(t, s, r.ID); got.State != Stopped || len(f.asked) != 0 {
		t.Fatalf("%s asked %v", got.State, f.asked)
	}
}

func TestAnAskingRunWaitsThroughARestart(t *testing.T) {
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	s.Stop()
	again := Open(s.path, f)
	t.Cleanup(func() { again.Stop(); again.Wait() })
	f.asked = nil
	again.Resume(context.Background())
	got := latest(t, again, r.ID)
	if got.State != Asking || got.Question != run.Question || !slices.Equal(f.asked, []Question{run.Question}) {
		t.Fatalf("%s %+v asked %v", got.State, got.Question, f.asked)
	}
	f.apply = nil
	must(t, answer(again, r, got, got.Question, Again))
	if got = latest(t, again, r.ID); got.State != Done {
		t.Fatalf("%s %v", got.State, states(got))
	}
}

func TestAnAskingScheduleGoesOnAsOneAndBlocksTheNext(t *testing.T) {
	f := &fake{apply: map[string]State{"restart a": Failed}}
	s, _ := open(t, f)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	r, err := s.Save(Routine{Name: "n", Steps: []Step{step(Restart, Ask, "a", "b")}, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}})
	must(t, err)
	due := func(at time.Time) {
		now = at
		s.due(context.Background())
		s.Wait()
	}
	due(time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	run := latest(t, s, r.ID)
	if run.State != Asking || run.Cause != BySchedule {
		t.Fatalf("%s %s", run.Cause, run.State)
	}
	due(time.Date(2030, 1, 2, 2, 0, 0, 0, time.UTC))
	v, _ := s.Get(context.Background(), r.ID)
	if v.Runs[0].Reason != "schedule_busy" || v.Runs[1].State != Asking || !slices.Equal(f.missed, []string{"schedule_busy"}) {
		t.Fatalf("%+v %v", v.Runs, f.missed)
	}
	f.apply, f.ran = nil, nil
	must(t, answer(s, r, run, run.Question, Again))
	s.Wait()
	v, _ = s.Get(context.Background(), r.ID)
	if got := v.Runs[1]; got.State != Done || got.Person.By != "" || !slices.Equal(f.ran, []string{"schedule", "schedule"}) {
		t.Fatalf("%s %+v ran %v", got.State, got.Person, f.ran)
	}
}

func TestAWebhookStartsARunAsAScheduleDoes(t *testing.T) {
	f := &fake{}
	s, _ := open(t, f)
	r := save(t, s, step(Restart, "", "a"))
	if _, err := s.Webhook("rtn_none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no routine: %v", err)
	}
	var second error
	f.during = func() { f.during = nil; _, second = s.Webhook(r.ID) }
	id, err := s.Webhook(r.ID)
	must(t, err)
	run := latest(t, s, r.ID)
	if run.ID != id || run.Cause != ByWebhook || run.State != Done || !slices.Equal(f.ran, []string{"schedule"}) {
		t.Fatalf("%+v ran %v", run, f.ran)
	}
	if !errors.Is(second, ErrActive) {
		t.Errorf("while one runs: %v", second)
	}
}

// A run of a routine of the settings file is not gone on with once the file, read
// at the next start, no longer has those steps.
func TestTheSettingsFileLeavesARunBehind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	was := Routine{ID: "rtn_file", Name: "weekly", Steps: []Step{step(Restart, Ask, "a", "b", "c")}, Version: 5, Written: "a b c"}
	schedule, steps := was, was
	schedule.Version, schedule.Schedule = 6, &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}
	steps.Version, steps.Written, steps.Steps = 7, "a", []Step{step(Restart, Ask, "a")}
	other := Routine{ID: "rtn_other", Name: "renamed", Steps: []Step{step(Stop, "", "a")}, Version: 1, Written: "other"}
	for name, c := range map[string]struct {
		now  []Routine
		ends bool
	}{
		"the routine is gone":                  {nil, true},
		"it has other steps":                   {[]Routine{steps}, true},
		"only its schedule changed":            {[]Routine{schedule}, false},
		"another routine has another name now": {[]Routine{was, other}, false},
	} {
		for _, asks := range []bool{true, false} {
			f := &fake{world: map[string]bool{}}
			if asks {
				f.apply = map[string]State{"restart a": Failed}
			}
			s, path := open(t, f)
			s.Fix(func() []Routine { return []Routine{was} })
			if !asks {
				f.during = func() { f.during = nil; s.Stop() }
			}
			run := planned(t, s, was.ID)
			must(t, s.Start(ctx, was.ID, run.ID, alice, yes))
			s.Wait()
			sent := len(f.sent)
			f.apply = nil
			again := Open(path, f)
			t.Cleanup(func() { again.Stop(); again.Wait() })
			again.Fix(func() []Routine { return c.now })
			// Before Resume too, it takes no answer.
			if c.ends && asks {
				if err := answer(again, was, run, Question{Number: 1}, Skip); !errors.Is(err, ErrNotAsked) {
					t.Errorf("%s: an answer: %v", name, err)
				}
			}
			again.Resume(ctx)
			again.Wait()
			got := again.kept(was.ID).Runs[0]
			want := Done
			switch {
			case c.ends:
				want = Interrupted
			case asks:
				want = Asking
			}
			if got.State != want {
				t.Errorf("%s, asking %v: %s, want %s", name, asks, got.State, want)
			}
			if c.ends && len(f.sent) != sent {
				t.Errorf("%s, asking %v: sent %v", name, asks, f.sent[sent:])
			}
		}
	}
}

// Skipped times do not push a run that asks out of the history.
func TestARunThatAsksStaysInTheHistory(t *testing.T) {
	t.Parallel()
	f := &fake{apply: map[string]State{"restart a": Failed}}
	s, _ := open(t, f)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	r, err := s.Save(Routine{Name: "n", Steps: []Step{step(Restart, Ask, "a")}, Schedule: &webhooks.DailySchedule{At: "02:00", Zone: "UTC"}})
	must(t, err)
	for day := 1; day <= history+3; day++ {
		now = time.Date(2030, 1, day, 2, 0, 0, 0, time.UTC)
		s.due(context.Background())
		s.Wait()
	}
	v, err := s.Get(context.Background(), r.ID)
	must(t, err)
	if len(v.Runs) != history || v.Runs[history-1].State != Asking || v.Runs[0].State != Skipped || f.ran == nil || len(f.sent) != 1 {
		t.Fatalf("%d runs, oldest %s, sent %v", len(v.Runs), v.Runs[len(v.Runs)-1].State, f.sent)
	}
}

// A stack that failed and is then passed over on Try again, as one is that the
// failure left stopped, leaves the run failed and is still to be continued.
func TestAFailedItemThatIsSkippedOnTryAgainFailsTheRun(t *testing.T) {
	t.Parallel()
	f := &fake{}
	s, r, run := asking(t, f, Failed)
	f.apply = map[string]State{"restart b": Skipped}
	must(t, answer(s, r, run, run.Question, Again))
	got := latest(t, s, r.ID)
	if got.State != Failed || !slices.Equal(states(got), []State{Succeeded, Skipped, Succeeded}) {
		t.Fatalf("%s %v", got.State, states(got))
	}
	next, err := s.Continue(context.Background(), r.ID, got.ID, alice)
	must(t, err)
	s.Wait()
	if len(next.Items) != 1 || next.Items[0].ID != "b" {
		t.Errorf("continued: %+v", next.Items)
	}
}
