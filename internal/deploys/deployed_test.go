package deploys

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Declined, fenced, reviewed, stop, start, restart and job records changed nothing
// that counts, and records for another host are not this stack's.
func TestHostAttemptsInLedgerTerms(t *testing.T) {
	t.Parallel()
	ws := func(action hostdeploy.Action, outcome hostdeploy.Outcome, ago time.Duration, result string) *hostdeploy.Record {
		return hosttest.Record("local", action, outcome, "workspace", "", ago, result)
	}
	reviewed := ws("up", "", time.Minute, "")
	reviewed.State = hostdeploy.StateReviewed
	fenced := ws("up", "failed", time.Minute, "")
	fenced.Fenced = true
	old := ws("up", "", 2*time.Hour, "")
	old.SentAt = nil // made before records kept when they were sent
	recs := []*hostdeploy.Record{
		reviewed, fenced, old,
		ws("up", "declined", time.Minute, ""),
		ws("stop", "succeeded", time.Minute, ""),
		hosttest.Record("h1", "up", "succeeded", "workspace", "", time.Minute, ""),
		ws("up", "running", time.Minute, ""),
		ws("up", "succeeded", time.Hour, ""),
		hosttest.Record("local", "up", "succeeded", "git", "abc1234", time.Hour, ""),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"not_attempted"},{"verb":"network","state":"kept"}]}`),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"done"},{"verb":"create","state":"not_attempted"}]}`),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"recreate","state":"failed"}]}`),
		ws("up", "cancelled", time.Hour, `{"outcome":"cancelled","resources":[{"verb":"create","state":"unknown"}]}`),
		ws("up", "failed", time.Hour, ""),
		ws("up", "unknown", time.Hour, ""),
		ws("down", "succeeded", time.Hour, ""),
		ws("teardown", "succeeded", time.Hour, ""),
		ws("teardown", "unknown", time.Hour, ""),
		ws("restart", "succeeded", time.Hour, ""),
		ws(hostdeploy.ActionJob, "succeeded", time.Hour, ""),
		// Steps Dill names as left out or with nothing to do changed nothing.
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"not_attempted"},{"verb":"save","state":"not_needed"},{"verb":"save","state":"skipped"}]}`),
	}
	got := hostAttempts(recs, "local")
	type want struct {
		action  string
		state   attemptState
		effects string
	}
	wants := []want{
		{"deploy", attemptPending, ""},
		{"deploy", attemptPending, ""},
		{"deploy", attemptOK, ""},
		{"deploy", attemptOK, ""},
		{"deploy", attemptError, "none"},
		{"deploy", attemptError, "partial"},
		{"deploy", attemptError, "partial"}, // a failed resource may have changed the engine
		{"deploy", attemptUnknown, "unknown"},
		{"deploy", attemptUnknown, "unknown"},
		{"deploy", attemptUnknown, ""},
		{"down", attemptOK, ""},
		{"teardown", attemptOK, ""},
		{"teardown", attemptUnknown, ""},
		{"deploy", attemptError, "none"},
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d records: %+v", len(got), got)
	}
	for i, w := range wants {
		a := got[i]
		if a.Action != w.action || a.State != w.state || a.Effects != w.effects {
			t.Errorf("%d: got %s %d %q, want %+v", i, a.Action, a.State, a.Effects, w)
		}
	}
	if !got[0].StartedAt.Equal(old.CreatedAt) || !got[1].StartedAt.Equal(*recs[6].SentAt) {
		t.Error("a record starts when it was sent, or when it was made if that was not kept")
	}
}

// The state is read from the deploy records of this stack on one host.
func TestDeployStateReadsTheDeployRecords(t *testing.T) {
	t.Parallel()
	stack := &store.Stack{ID: "demo", Name: "demo", CreatedAt: time.Now().Add(-24 * time.Hour)}
	dir := t.TempDir()
	records := hostdeploy.NewStore(dir)
	mine := hosttest.Record("local", "up", "succeeded", "workspace", "", time.Hour, "")
	for _, rec := range []*hostdeploy.Record{mine, hosttest.Record("h1", "up", "unknown", "workspace", "", time.Minute, "")} {
		testutil.OK(t, records.Save(rec))
	}
	stacks := testutil.Stacks(t, "")
	s, err := New(Deps{Stacks: stacks, Requests: hosttest.Requests(nil, records), Hosts: &Hosts{}, Dill: dill.New(), Git: git.New()})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := s.DeployState(stack, "local"); err != nil || d.State != StateDeployed || d.Last.RequestID != mine.RequestID {
		t.Fatalf("got %+v %v", d, err)
	}
	recreated := &store.Stack{ID: "demo", Name: "demo", CreatedAt: time.Now()}
	if d, err := s.DeployState(recreated, "local"); err != nil || d.State != StateNever {
		t.Fatalf("records of an earlier stack of the same name: %+v %v", d, err)
	}
	testutil.Write(t, filepath.Join(dir, "demo", strings.Repeat("f", 32)+".json"), "{")
	if _, err := s.DeployState(stack, "local"); err == nil {
		t.Fatal("unreadable deploy records were read")
	}
}
