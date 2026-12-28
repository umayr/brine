package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Synthetic stacks for what was last deployed. None of them exists on disk
// beyond a registration.
var deployedStacks = []string{"mailer", "archive", "billing", "search", "rollout"}

// deployRow is one deploy record of Brine's own agent for a synthetic stack.
type deployRow struct {
	stack   string
	action  hostdeploy.Action
	outcome hostdeploy.Outcome
	result  string
	ago     time.Duration
}

const (
	// A failed request whose resources were all left alone changed nothing.
	resultUntouched = `{"outcome":"failed","resources":[{"state":"not_attempted"}]}`
	// A failed resource may have changed the engine, so the effects are partial.
	resultPartial = `{"outcome":"failed","resources":[{"verb":"recreate","state":"failed"}]}`
)

// deployedRows is the deploy history. The records are real ones in the agent's
// store; Brine derives what each page says from them.
var deployedRows = []deployRow{
	// deployed and nothing newer
	{"observability", "up", "succeeded", "", 3 * time.Hour},
	{"observability", "restart", "succeeded", "", 100 * time.Hour},
	// deployed, and the source changed since
	{"homepage", "up", "succeeded", "", 26 * time.Hour},
	// the newest deploy has an unknown outcome, so nothing is claimed
	{"mailer", "up", "unknown", "", 40 * time.Minute},
	{"mailer", "up", "succeeded", "", 30 * time.Hour},
	{"mailer", "stop", "unknown", "", 100 * time.Hour},
	// a deploy is running now; the older record is history, not current
	{"rollout", "up", "running", "", 20 * time.Second},
	{"rollout", "up", "succeeded", "", 6 * time.Hour},
	// the newest deploy failed without touching anything, so the earlier one stands
	{"billing", "up", "failed", resultUntouched, 20 * time.Minute},
	{"billing", "up", "succeeded", "", 50 * time.Hour},
	{"billing", "restart", "failed", resultPartial, 100 * time.Hour},
	// deployed, but the files were edited since
	{"search", "up", "succeeded", "", 5 * time.Hour},
	// archive was never deployed from Brine
}

// driftSnapshot is the snapshot the seeded deploys used. A plan of it is a
// drift check, which the fixture agent answers per stack: observability still
// matches, search is refused for a secret file, and the others changed.
var driftSnapshot = hexRun("7", 32)

// driftFields gives a deploy that succeeded what a real one keeps: the
// snapshot, the request, the engine and the digests of the files and variables
// it used, which are the stack's current ones. The files of homepage, billing and
// search changed since.
func driftFields(rec *hostdeploy.Record, records *hostdeploy.Store, stacks *store.FSStore, variables *configvars.Store) error {
	stack, err := stacks.Get(rec.StackID)
	if err != nil {
		return nil // a synthetic stack with nothing on disk
	}
	req, err := protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: rec.Stack,
		Recipe: &agentapi.DeployRecipe{SnapshotId: driftSnapshot, Entrypoint: stack.EffectiveEntrypoint()}})
	if err != nil {
		return err
	}
	vars, err := variables.Effective(rec.StackID)
	if err != nil {
		return err
	}
	if rec.VariablesDigest, err = records.Digest(vars); err != nil {
		return err
	}
	// A source that cannot be read, as some fixtures' is on purpose, keeps no
	// digest: whether it changed is then unknown.
	digest, _ := hostdeploy.ArchiveDigest(hostdeploy.Source{Archive: func() (io.ReadCloser, error) {
		names, _, err := stacks.SourceReport(rec.StackID)
		if err != nil {
			return nil, err
		}
		return hostdeploy.ArchiveFiles(names, func(n string) (string, error) { return stacks.ReadSourceFile(rec.StackID, n) })
	}})
	if slices.Contains([]string{"homepage", "billing", "search"}, rec.Stack) {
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
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xe0+i), Stack: r.stack, StackID: idOf(r.stack), Host: hostdeploy.LocalHost, Actor: "operator",
			Action: r.action, CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(3 * time.Second), Source: "workspace",
			State: hostdeploy.StateRecorded, Outcome: r.outcome,
		}
		if r.outcome == "running" {
			rec.State = hostdeploy.StateSending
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
		// finished earlier says so, as the time shown is when it ended.
		if err := stampUpdated(filepath.Join(dir, "host-deploys", string(idOf(r.stack)), rec.RequestID+".json"), sent.Add(3*time.Second)); err != nil {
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
