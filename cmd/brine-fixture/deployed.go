package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
	"google.golang.org/protobuf/encoding/protojson"
)

// Synthetic stacks for the deployed-revision markers. None of them exists on disk
// beyond a registration; the revisions and attempts below are served from memory.
var deployedStacks = []string{"mailer", "archive", "billing", "search", "rollout"}

type fixtureDeployed struct {
	revisions int
	edited    bool // the workspace differs from the newest retained revision
}

func revisionID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

// deployRow is one deploy record of Brine's own agent for a synthetic stack.
type deployRow struct {
	stack, action, outcome, result string
	rev                            int // the retained revision it deployed; 0 keeps none
	ago                            time.Duration
}

const (
	// A failed request whose resources were all left alone changed nothing.
	resultUntouched = `{"outcome":"failed","resources":[{"state":"not_attempted"}]}`
	// A failed resource may have changed the engine, so the effects are partial.
	resultPartial = `{"outcome":"failed","resources":[{"verb":"recreate","state":"failed"}]}`
)

// deployedRows is the history the deployed-revision markers are read from. The
// records are real ones in the agent's store; Brine derives each marker from them.
var deployedRows = []deployRow{
	// deployed r3 and nothing newer
	{"observability", "up", "succeeded", "", 3, 3 * time.Hour},
	{"observability", "restart", "succeeded", "", 0, 100 * time.Hour},
	// deployed r2, source is at r4
	{"homepage", "up", "succeeded", "", 2, 26 * time.Hour},
	// the newest deploy has an unknown outcome, so nothing is claimed
	{"mailer", "up", "unknown", "", 2, 40 * time.Minute},
	{"mailer", "up", "succeeded", "", 1, 30 * time.Hour},
	{"mailer", "stop", "unknown", "", 0, 100 * time.Hour},
	// a deploy is running now; the older r2 record is history, not current
	{"rollout", "up", "running", "", 3, 20 * time.Second},
	{"rollout", "up", "succeeded", "", 2, 6 * time.Hour},
	// the r2 deploy failed without touching anything, so r1 stays the deployed marker
	{"billing", "up", "failed", resultUntouched, 2, 20 * time.Minute},
	{"billing", "up", "succeeded", "", 1, 50 * time.Hour},
	{"billing", "restart", "failed", resultPartial, 0, 100 * time.Hour},
	// deployed r2 = newest retained revision, but the files were edited since
	{"search", "up", "succeeded", "", 2, 5 * time.Hour},
	// archive was never deployed from Brine
}

// driftSnapshot is the snapshot the seeded deploys used. A plan of it is a
// drift check, which the fixture agent answers per stack: observability still
// matches, search is refused for a secret file, and the others changed.
var driftSnapshot = hexRun("7", 32)

// driftFields gives a deploy that succeeded what a real one keeps: the
// snapshot, the request, the engine and the digests of the files and variables
// it used, which are the stack's current ones. homepage's files changed since.
func driftFields(rec *hostdeploy.Record, records *hostdeploy.Store, stacks *store.FSStore, variables *configvars.Store) error {
	stack, err := stacks.Get(rec.Stack)
	if err != nil {
		return nil // a synthetic stack with nothing on disk
	}
	req, err := protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: rec.Stack,
		Recipe: &agentapi.DeployRecipe{SnapshotId: driftSnapshot, Entrypoint: stack.EffectiveEntrypoint()}})
	if err != nil {
		return err
	}
	vars, err := variables.Effective(rec.Stack)
	if err != nil {
		return err
	}
	if rec.VariablesDigest, err = records.Digest(vars); err != nil {
		return err
	}
	// A source that cannot be read, as some fixtures' is on purpose, keeps no
	// digest: whether it changed is then unknown.
	digest, _ := hostdeploy.ArchiveDigest(hostdeploy.Source{Archive: func() (io.ReadCloser, error) {
		names, _, err := stacks.SourceReport(rec.Stack)
		if err != nil {
			return nil, err
		}
		return hostdeploy.ArchiveFiles(names, func(n string) (string, error) { return stacks.ReadSourceFile(rec.Stack, n) })
	}})
	if rec.Stack == "homepage" {
		digest = hexRun("d", 64)
	}
	rec.SnapshotID, rec.Request, rec.EngineID, rec.ArchiveDigest = driftSnapshot, req, "docker:fixture", digest
	return nil
}

// seedDeployed saves deployedRows as the agent's deploy records.
func seedDeployed(st *hostdeploy.Store, dir string, stacks *store.FSStore, variables *configvars.Store) error {
	now := time.Now().UTC()
	for i, r := range deployedRows {
		sent := now.Add(-r.ago)
		rec := &hostdeploy.Record{
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xe0+i), Stack: r.stack, Host: hostdeploy.LocalHost, Actor: "operator",
			Action: r.action, CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(3 * time.Second), Source: "workspace",
			State: hostdeploy.StateRecorded, Outcome: r.outcome,
		}
		if r.outcome == "running" {
			rec.State = hostdeploy.StateSending
		}
		if r.rev > 0 {
			rec.Revision = revisionID(r.rev)
		}
		if r.result != "" {
			rec.Result = json.RawMessage(r.result)
		}
		if r.action == "up" && r.outcome == "succeeded" {
			if err := driftFields(rec, st, stacks, variables); err != nil {
				return err
			}
		}
		if err := st.Save(rec); err != nil {
			return err
		}
		// Save stamps the record with the time it is saved; a deploy that
		// finished earlier says so, as the marker's time is when it ended.
		if err := stampUpdated(filepath.Join(dir, "host-deploys", r.stack, rec.RequestID+".json"), sent.Add(3*time.Second)); err != nil {
			return err
		}
	}
	return nil
}

// stampUpdated sets the updated_at of a saved record.
func stampUpdated(path string, at time.Time) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields["updated_at"], err = json.Marshal(at); err != nil {
		return err
	}
	raw, err = json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func newFixtureDeployed() map[string]fixtureDeployed {
	return map[string]fixtureDeployed{
		"observability": {3, false},
		"homepage":      {4, false},
		"mailer":        {2, false},
		"archive":       {2, false},
		"rollout":       {3, false},
		"billing":       {2, false},
		"search":        {2, true},
	}
}

// fixtureSource implements the source history read side the UI uses.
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
