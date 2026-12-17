package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
)

// Synthetic stacks for the deployed-revision markers. None of them exists on disk
// beyond a registration; the revisions and attempts below are served from memory.
var deployedStacks = []string{"mailer", "archive", "billing", "search", "rollout"}

type fixtureDeployed struct {
	revisions int
	edited    bool // the workspace differs from the newest retained revision
	records   func(now time.Time) []localattempts.Record
}

func revisionID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

func fixtureAttempt(action string, state localattempts.State, rev string, ago time.Duration, now time.Time) localattempts.Record {
	started := now.Add(-ago)
	r := localattempts.Record{ID: fmt.Sprintf("%032x", started.UnixNano()), Input: localattempts.Input{Stack: "x", Actor: "operator", Source: "workspace", Action: action, SourceRevision: rev}, State: state, StartedAt: started}
	if state != localattempts.Pending {
		r.FinishedAt = started.Add(3 * time.Second)
	}
	return r
}

// withOperation attaches the dill.operation/1 evidence Dill reported for a synthetic
// attempt. The oldest record of a few stacks carries it, so the deployed-revision
// states above are unchanged.
func withOperation(r localattempts.Record, outcome, effects string) localattempts.Record {
	r.Operation = &localattempts.Operation{ID: "op_" + r.ID, Outcome: outcome, Effects: effects}
	return r
}

func newFixtureDeployed() map[string]fixtureDeployed {
	ok := localattempts.ReturnedOK
	return map[string]fixtureDeployed{
		// deployed r3 and nothing newer
		"observability": {3, false, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", ok, revisionID(3), 3*time.Hour, n), withOperation(fixtureAttempt("restart", ok, "", 100*time.Hour, n), "succeeded", "complete")}
		}},
		// deployed r2, source is at r4
		"homepage": {4, false, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", ok, revisionID(2), 26*time.Hour, n)}
		}},
		// the newest deploy has an unknown outcome, so nothing is claimed
		"mailer": {2, false, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", localattempts.Unknown, revisionID(2), 40*time.Minute, n), fixtureAttempt("deploy", ok, revisionID(1), 30*time.Hour, n), withOperation(fixtureAttempt("stop", localattempts.Unknown, "", 100*time.Hour, n), "unknown", "unknown")}
		}},
		// never deployed from Brine
		"archive": {2, false, func(time.Time) []localattempts.Record { return nil }},
		// a deploy is running now; the older r2 record is history, not current
		"rollout": {3, false, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", localattempts.Pending, revisionID(3), 20*time.Second, n), fixtureAttempt("deploy", ok, revisionID(2), 6*time.Hour, n)}
		}},
		// the r2 deploy failed, so r1 stays the deployed marker
		"billing": {2, false, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", localattempts.ReturnedError, revisionID(2), 20*time.Minute, n), fixtureAttempt("deploy", ok, revisionID(1), 50*time.Hour, n), withOperation(fixtureAttempt("restart", localattempts.ReturnedError, "", 100*time.Hour, n), "failed", "partial")}
		}},
		// deployed r2 = newest retained revision, but the files were edited since
		"search": {2, true, func(n time.Time) []localattempts.Record {
			return []localattempts.Record{fixtureAttempt("deploy", ok, revisionID(2), 5*time.Hour, n)}
		}},
	}
}

// fixtureLedger and fixtureSource implement the read sides the UI uses.
type fixtureLedger struct {
	stacks map[string]fixtureDeployed
	now    time.Time
}

func (l fixtureLedger) List(stack string, _ time.Time) ([]localattempts.Record, error) {
	d, ok := l.stacks[stack]
	if !ok || d.records == nil {
		return []localattempts.Record{}, nil
	}
	out := d.records(l.now)
	for i := range out {
		out[i].Input.Stack = stack
		out[i].Input.RegisteredAt = time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
		out[i].Input.SourceUpdatedAt = out[i].Input.RegisteredAt
		out[i].Input.TargetDigest = strings.Repeat("a", 64)
	}
	return out, nil
}

type fixtureSource struct{ stacks map[string]fixtureDeployed }

func (s fixtureSource) ReviewSource(_ context.Context, name string) (store.SourceView, error) {
	d, ok := s.stacks[name]
	if !ok {
		return store.SourceView{}, store.ErrSourceUnavailable
	}
	v := store.SourceView{Scope: name, Entrypoint: "compose.pkl", Files: map[string][]byte{"compose.pkl": []byte("head\n")}}
	if d.edited {
		v.Files = map[string][]byte{"compose.pkl": []byte("edited\n")}
	}
	for i := 1; i <= d.revisions; i++ {
		v.Revisions = append(v.Revisions, revisionID(i))
	}
	return v, nil
}
func (fixtureSource) CommitSource(context.Context, string, string, store.SourceChange) error {
	return store.ErrSourceUnavailable
}
func (fixtureSource) CommitAutomaticCheckpoint(context.Context, string, string, store.SourceChange) error {
	return store.ErrSourceUnavailable
}
func (fixtureSource) SourceCheckpointDefault() (bool, error)                 { return false, nil }
func (fixtureSource) SetSourceCheckpointDefault(context.Context, bool) error { return nil }
func (fixtureSource) PutChain(context.Context, string, []string, []snapshothistory.SourceRevision) ([]string, error) {
	return nil, store.ErrSourceUnavailable
}
func (s fixtureSource) Get(scope, id string) (snapshothistory.SourceRevision, error) {
	d, ok := s.stacks[scope]
	if !ok {
		return snapshothistory.SourceRevision{}, store.ErrSourceUnavailable
	}
	for i := 1; i <= d.revisions; i++ {
		if revisionID(i) == id {
			parent := ""
			if i > 1 {
				parent = revisionID(i - 1)
			}
			return snapshothistory.SourceRevision{Parent: parent, Actor: "operator", Entrypoint: "compose.pkl", Created: time.Date(2026, 1, i, 9, 30, 0, 0, time.UTC), Files: map[string][]byte{"compose.pkl": []byte("head\n")}}, nil
		}
	}
	return snapshothistory.SourceRevision{}, store.ErrSourceUnavailable
}
func (fixtureSource) Usage(context.Context) (snapshothistory.SourceArchiveUsage, error) {
	return snapshothistory.SourceArchiveUsage{}, errors.New("synthetic archive usage unavailable")
}

// ExistingManualIntents reports an empty, readable request ledger.
func (s *fixtureStore) ExistingManualIntents() ([]store.ManualDeploymentIntent, error) {
	if s.activity != nil {
		return s.activity.intents()
	}
	return []store.ManualDeploymentIntent{}, nil
}

// restartCounts are synthetic engine restart counters by container name.
// Containers that are absent here are "not reported", which is not zero.
var restartCounts = map[string]uint64{
	"grafana": 0, "prometheus": 12, "homepage": 3, "fixture-web": 2,
	"sonarr": 41, "queue": 7, "loki": 1,
}

func (f *fixtureEngine) ReadRestartCounts(_ context.Context, list []engine.ContainerInfo) map[string]uint64 {
	if !f.restarts {
		return nil
	}
	out := map[string]uint64{}
	for _, c := range list {
		if n, ok := restartCounts[c.Name]; ok {
			out[c.ID] = n
		}
	}
	return out
}
