package findings

import (
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

func wire(t *testing.T, m proto.Message) []byte {
	t.Helper()
	data, err := protojson.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Automatic work told not now for a day is found, until something goes ahead.
func TestNotNowForADay(t *testing.T) {
	t.Parallel()
	declined := func(id string, age, first time.Duration, checkFailed bool) Deploy {
		d := deployAt("games", "box", hostdeploy.ActionUp, hostdeploy.OutcomeDeclined, age)
		d.Record.RequestID, d.Record.PlannedBy, d.Record.Reason = id, hostdeploy.AutomaticPlanner, host.ReasonNotNow
		d.Record.NotNowSince = now.Add(-first)
		d.Record.Result = wire(t, &agentapi.DeployResult{NotNow: []*agentapi.NotNow{{Service: "game", Job: "nobody-playing", CheckFailed: checkFailed, Said: "private words"}}})
		return d
	}
	went := func(plan *agentapi.DeployPlan) Deploy {
		d := deployAt("games", "box", hostdeploy.ActionUp, hostdeploy.OutcomeSucceeded, time.Minute)
		d.Record.Plan = wire(t, plan)
		return d
	}
	asks := &agentapi.DeployPlan{AsksFirst: []string{"game"}, Asks: []*agentapi.PlannedAsk{{Service: "game"}}}
	// waits says automatic work of the stack still waits over a no.
	found := func(waits bool, off map[Kind]bool, records ...Deploy) (out []string) {
		asking := map[string]bool{"local/games": waits}
		for _, f := range Judge(Facts{DeploysRead: Done, Deploys: records, NotNowWaits: asking, Off: off, PendingAfter: time.Hour}, now).Findings {
			out = append(out, string(f.Kind)+": "+f.Word+f.Reason)
		}
		return out
	}
	stands := []string{"not_now: game has said not now for a day"}
	first := declined("first", 30*time.Hour, 30*time.Hour, false)
	again := declined("again", 5*time.Minute, 30*time.Hour, true)

	anyway := went(asks)
	anyway.Record.Anyway = []hostdeploy.NotNow{{Service: "game"}}
	keeper := went(asks)
	keeper.Record.Unasked = true
	old := declined("old", 25*time.Hour+time.Minute, 48*time.Hour, false)
	cancelled := declined("cancelled", time.Minute, 30*time.Hour, false)
	cancelled.Record.NotNowSince = time.Time{}
	unnamed := declined("unnamed", time.Minute, 30*time.Hour, false)
	unnamed.Record.Result = wire(t, &agentapi.DeployResult{})

	for name, c := range map[string]struct {
		records []Deploy
		waits   bool
		off     map[Kind]bool
		want    []string
	}{
		"not yet a day":          {records: []Deploy{declined("new", time.Minute, 23*time.Hour+59*time.Minute, false)}},
		"a day":                  {records: []Deploy{first, again}, want: stands},
		"a check that failed":    {records: []Deploy{again}, want: stands},
		"a yes":                  {records: []Deploy{again, went(asks)}},
		"gone ahead anyway":      {records: []Deploy{again, anyway}},
		"nobody asks any more":   {records: []Deploy{again, went(&agentapi.DeployPlan{})}},
		"the keeper asks nobody": {records: []Deploy{again, keeper}, want: stands},
		"turned off":             {records: []Deploy{again}, off: map[Kind]bool{NotNowForADay: true}},
		// A rule asks once a day.
		"asked a day ago":           {records: []Deploy{declined("daily", 25*time.Hour, 48*time.Hour, false)}, want: stands},
		"not asked since":           {records: []Deploy{old}},
		"still waiting":             {records: []Deploy{old}, waits: true, want: stands},
		"the wait was cancelled":    {records: []Deploy{first, cancelled}},
		"nobody known to have said": {records: []Deploy{unnamed}, want: []string{"not_now: Apps have said not now for a day"}},
	} {
		if got := found(c.waits, c.off, c.records...); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A "not now" changed nothing: it is no failed deploy, and hides none.
func TestANotNowIsNotAFailure(t *testing.T) {
	t.Parallel()
	failed := deployAt("games", "box", hostdeploy.ActionUp, hostdeploy.OutcomeFailed, time.Hour)
	no := deployAt("games", "box", hostdeploy.ActionUp, hostdeploy.OutcomeDeclined, time.Minute)
	no.Record.RequestID, no.Record.Reason = "no", host.ReasonNotNow
	no.Record.Result = wire(t, &agentapi.DeployResult{NotNow: []*agentapi.NotNow{{Service: "game"}}})
	if got := OutcomeWords(no.Record); got != "Deploy not done, nothing changed" {
		t.Errorf("words: %q", got)
	}
	if f, ok := DeployFinding(no, now, time.Hour); ok {
		t.Fatalf("%+v", f)
	}
	got := Judge(Facts{DeploysRead: Done, Deploys: []Deploy{failed, no}, PendingAfter: time.Hour}, now).Findings
	if len(got) != 1 || got[0].Kind != DeployFailed || got[0].Request != failed.Record.RequestID {
		t.Fatalf("%+v", got)
	}
}
