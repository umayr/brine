package findings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// A job that missed a time of its schedule is found, beside what its runs say.
func TestAMissedTimeIsFound(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 7, 40, 0, 0, time.UTC)
	missed := func(why string) deploys.StackRuns {
		runs := current()
		runs.Overdue = map[string]deploys.Overdue{"migrate": {At: at, Why: why}}
		return runs
	}
	for why, words := range map[string]string{
		"missed":         "Nothing could start it in time.",
		"host_no_answer": "Host no answer.",
		"job_required":   RefusalSentences["job_required"],
	} {
		want := []string{"job_overdue: Missed 07:40: Job migrate was not started by its schedule. " + words}
		if got := jobSaid(jobFacts(missed(why))); !slices.Equal(got, want) {
			t.Errorf("%s: %q", why, got)
		}
	}

	// One of another day says so.
	runs := missed("missed")
	runs.Overdue["migrate"] = deploys.Overdue{At: at.AddDate(0, 0, -1), Why: "missed"}
	if got := jobSaid(jobFacts(runs)); len(got) != 1 || !strings.HasPrefix(got[0], "job_overdue: Missed yesterday 07:40: ") {
		t.Errorf("of yesterday: %q", got)
	}

	// A host that is away is told of as that, and not twice.
	facts := jobFacts(missed("missed"))
	facts.Stacks = []*store.Stack{{ID: "blog", Name: "blog", Host: "h1"}}
	facts.HostsRead, facts.Hosts = Done, []hosts.Host{{ID: "h1", Name: "edge"}}
	if got := jobSaid(facts); len(got) != 0 {
		t.Error("away", got)
	}
	facts.Hosts[0].Connected = true
	if got := jobSaid(facts); len(got) != 1 {
		t.Error("back", got)
	}
}

// A scheduled start that did not happen is no failed deploy: the job's being
// overdue says it, where it is to be said at all.
func TestADeclinedScheduledStartIsNotAFailure(t *testing.T) {
	t.Parallel()
	for _, outcome := range []hostdeploy.Outcome{hostdeploy.OutcomeDeclined, hostdeploy.OutcomeFailed} {
		start := started("r1", runNow.Add(-time.Minute), hostdeploy.ActionJobStart, outcome)
		start.Record.Scheduled = true
		facts := jobFacts(current())
		facts.DeploysRead, facts.Deploys = Done, []Deploy{start}
		if got := jobSaid(facts); len(got) != 0 {
			t.Error(outcome, got)
		}
		start.Record.Scheduled = false
		if got := jobSaid(facts); len(got) != 1 {
			t.Error("a person's", outcome, got)
		}
	}
}

func TestATimeGoneByNamesItsDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 0, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{now.Add(-10 * time.Minute), "00:20"},
		{now.Add(-time.Hour), "yesterday 23:30"},
		{now.Add(-3 * 24 * time.Hour), "7 Mar 00:30"},
		{now.Add(-time.Hour).In(time.FixedZone("east", 3600)), "00:30"},
	} {
		if got := PastTime(c.at, now); got != c.want {
			t.Errorf("%v: %q, want %q", c.at, got, c.want)
		}
	}
}
