package findings

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// A save that missed a time of its schedule is found, saying the service, apart
// from a job of the same name.
func TestAMissedSaveIsFound(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 7, 40, 0, 0, time.UTC)
	for why, words := range map[string]string{
		"missed":       "Nothing could save it in time.",
		"stack_busy":   "The stack was busy.",
		"job_required": RefusalSentences["job_required"],
	} {
		runs := current()
		runs.Unsaved = map[string]deploys.Overdue{"db": {At: at, Why: why}}
		var got []string
		for _, f := range Judge(jobFacts(runs), runNow).Findings {
			if f.Kind == JobOverdue {
				if f.Subject.Service != "db" || f.Subject.Job != "" || f.Subject.StackID != "blog" {
					t.Errorf("subject: %+v", f.Subject)
				}
				got = append(got, f.Word+": "+f.Reason)
			}
		}
		want := []string{"Missed 07:40: The data of db was not saved by its schedule. " + words}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q", why, got)
		}
	}
}

// A failed scheduled save is said until every service of it was saved later, by
// schedule or by hand, or the stack as deployed since has no snapshot block.
func TestAFailedScheduledSaveStaysUntilItsServicesAreSaved(t *testing.T) {
	t.Parallel()
	of := func(age time.Duration, outcome hostdeploy.Outcome, scheduled bool, services ...string) Deploy {
		d := deployAt("web", "alpha", hostdeploy.ActionSave, outcome, age)
		d.Record.Scheduled = scheduled
		if scheduled {
			d.Record.Actor = "schedule"
		}
		request, err := json.Marshal(map[string][]string{"services": services})
		if err != nil {
			t.Fatal(err)
		}
		d.Record.Request = request
		return d
	}
	deployed := func(age time.Duration, snapshots string) Deploy {
		d := deployAt("web", "alpha", hostdeploy.ActionUp, hostdeploy.OutcomeSucceeded, age)
		d.Record.Plan = []byte(`{"images":{"items":[{"services":["db"]` + snapshots + `}]}}`)
		return d
	}
	failed := of(3*time.Hour, hostdeploy.OutcomeFailed, true, "db", "files")
	said := func(deploys ...Deploy) (out []string) {
		for _, f := range Judge(Facts{DeploysRead: Done, Deploys: deploys, PendingAfter: time.Hour}, now).Findings {
			if f.Kind == DeployFailed {
				out = append(out, f.Reason)
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		later []Deploy
		kept  bool
	}{
		"alone":                 {kept: true},
		"saved by schedule":     {later: []Deploy{of(time.Hour, hostdeploy.OutcomeSucceeded, true, "db", "files")}},
		"saved by hand":         {later: []Deploy{of(time.Hour, hostdeploy.OutcomeSucceeded, false)}},
		"saved apart":           {later: []Deploy{of(2*time.Hour, hostdeploy.OutcomeSucceeded, true, "db"), of(time.Hour, hostdeploy.OutcomeSucceeded, true, "files")}},
		"one of them saved":     {later: []Deploy{of(time.Hour, hostdeploy.OutcomeSucceeded, true, "db")}, kept: true},
		"another saved":         {later: []Deploy{of(time.Hour, hostdeploy.OutcomeSucceeded, true, "media")}, kept: true},
		"saved before":          {later: []Deploy{of(4*time.Hour, hostdeploy.OutcomeSucceeded, false)}, kept: true},
		"one under way":         {later: []Deploy{of(time.Minute, "", true, "db", "files")}, kept: true},
		"one not started":       {later: []Deploy{of(time.Hour, hostdeploy.OutcomeDeclined, true, "db", "files")}, kept: true},
		"no snapshot block now": {later: []Deploy{deployed(time.Hour, "")}},
		"a snapshot block yet":  {later: []Deploy{deployed(time.Hour, `,"snapshots":["db"]`)}, kept: true},
		"the block gone since":  {later: []Deploy{deployed(2*time.Hour, `,"snapshots":["db"]`), deployed(time.Hour, "")}},
	} {
		got := said(append([]Deploy{failed}, c.later...)...)
		if (len(got) > 0) != c.kept {
			t.Errorf("%s: %q, kept %v", name, got, c.kept)
		}
		if name == "alone" && (len(got) != 1 || !strings.HasSuffix(got[0], " Save of db, files. Sent by schedule to alpha.")) {
			t.Errorf("words: %q", got)
		}
	}
}

// A schedule of a save, as last deployed, counts as a backup.
func TestAScheduledSaveIsABackup(t *testing.T) {
	t.Parallel()
	facts := Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "a", Name: "writes"}}, ContainersRead: Done, StackBackupsRead: Done,
		Containers: []engine.ContainerInfo{{ID: "w", Name: "writes-db", Stack: "writes", State: "running", Status: "Up", WritesStorage: true}}}
	found := func(runs map[store.StackID]deploys.StackRuns) bool {
		facts.JobRuns = runs
		return slices.ContainsFunc(Judge(facts, now).Findings, func(f Finding) bool { return f.Kind == StackNoBackup })
	}
	if !found(nil) {
		t.Error("none found without a schedule")
	}
	if found(map[store.StackID]deploys.StackRuns{"a": {Answered: true, Current: true, SavesScheduled: true}}) {
		t.Error("found beside a scheduled save")
	}
}

// A missed save is told apart from another service's and from a job of its name,
// and another missed time is another occurrence, so that hiding one hides no other.
func TestMissedSavesAreToldApart(t *testing.T) {
	t.Parallel()
	missed := func(at time.Time) []Finding {
		facts := Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "a", Name: "app"}}, ContainersRead: Done,
			JobRuns: map[store.StackID]deploys.StackRuns{"a": {Answered: true, Current: true,
				Overdue: map[string]deploys.Overdue{"db": {At: at}}, Unsaved: map[string]deploys.Overdue{"db": {At: at}, "files": {At: at}}}}}
		return slices.DeleteFunc(Judge(facts, now).Findings, func(f Finding) bool { return f.Kind != JobOverdue })
	}
	first, second := missed(now.Add(-2*time.Hour)), missed(now.Add(-time.Hour))
	if len(first) != 3 || len(second) != 3 {
		t.Fatalf("%d and %d found", len(first), len(second))
	}
	seen := map[Identity]bool{}
	for i, f := range first {
		seen[f.Identity()] = true
		if f.Identity() != second[i].Identity() || len(f.Occurrence) != 1 || slices.Equal(f.Occurrence, second[i].Occurrence) {
			t.Errorf("%s: %+v %v, then %+v %v", f.Reason, f.Identity(), f.Occurrence, second[i].Identity(), second[i].Occurrence)
		}
	}
	if len(seen) != 3 {
		t.Errorf("not told apart: %v", seen)
	}
}
