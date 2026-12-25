package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Whatever refuses a deployment before its first change leaves the whole stack
// as it was: what it replaces, what it saves, what shares a network and what it
// removes.
func TestRefusedDeploymentTouchesNothing(t *testing.T) {
	no := errors.New("no")
	stored := json.RawMessage(`{"type":"bind","source":"/srv","target":"/srv","expect":{"id":"disk","file":".dill-storage"}}`)
	for _, tc := range []struct {
		name  string
		setup func(*stackEngine, map[string]*config.Service, *DeployOptions)
		want  error // or nil for one of its own type
		asked bool  // the caller was told that the first change comes
	}{
		{name: "the stack may be moving", want: no, setup: func(e *stackEngine, _ map[string]*config.Service, _ *DeployOptions) {
			e.fails["read volume"] = no
		}},
		{name: "the gate", want: no, setup: func(_ *stackEngine, _ map[string]*config.Service, o *DeployOptions) {
			o.Gate = func(context.Context, *Plan) error { return no }
		}},
		{name: "a pull", want: no, setup: func(e *stackEngine, _ map[string]*config.Service, o *DeployOptions) {
			e.fails["pull"], o.PullPolicy = no, "always"
		}},
		{name: "a rollback it cannot give", want: ErrRollbackUnsupported, setup: func(_ *stackEngine, _ map[string]*config.Service, o *DeployOptions) {
			o.Rollback = true
		}},
		{name: "storage that is not there", want: nil, setup: func(e *stackEngine, s map[string]*config.Service, _ *DeployOptions) {
			s["web"].Mounts = []json.RawMessage{stored}
			e.fails["probe"] = &orchestrator.StorageError{Failures: []orchestrator.StorageFailure{{State: orchestrator.StorageMissing}}}
		}},
		{name: "a probe", want: no, asked: true, setup: func(e *stackEngine, _ map[string]*config.Service, _ *DeployOptions) {
			e.fails["probe"] = no
		}},
		{name: "a save with no record", want: ErrSnapshotRequired, asked: true, setup: func(_ *stackEngine, _ map[string]*config.Service, o *DeployOptions) {
			o.Snapshots = nil
		}},
		{name: "what a save may have left", want: no, asked: true, setup: func(e *stackEngine, _ map[string]*config.Service, _ *DeployOptions) {
			e.fails["list jobs"] = no
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStackEngine("db", "vpn", "web", "gone")
			var changes []string
			e.at = func(op, service string) { changes = append(changes, op+" "+service) }
			services := map[string]*config.Service{"db": {Snapshot: dump()}, "vpn": {}, "web": {NetworkOwner: "vpn"}}
			var log []string
			asked := false
			o := DeployOptions{SavedData: SavedData{Snapshots: &saveRecords{log: &log}}}
			o.BeforeChange = func(context.Context) error { asked = true; return nil }
			tc.setup(e, services, &o)
			err := deployCut(context.Background(), t, e, services, o)
			if tc.want != nil && !errors.Is(err, tc.want) || tc.want == nil && !errors.As(err, new(*orchestrator.StorageError)) {
				t.Fatal(err)
			}
			if len(changes) > 0 || len(log) > 0 || asked != tc.asked {
				t.Errorf("changed %v, recorded %v, asked %v: %v", changes, log, asked, err)
			}
		})
	}
}

// An orphan that stays ends the deployment before any service is touched. The
// others go all the same.
func TestOrphanThatStaysEndsTheDeployment(t *testing.T) {
	e := newStackEngine("web", "gone1", "gone2")
	stays := errors.New("in use")
	e.fails["remove gone1"] = stays
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"web": {}}, DeployOptions{})
	if !errors.Is(err, stays) || e.state("web") != "old:running" || e.state("gone2") != "gone" {
		t.Errorf("web %s, gone2 %s: %v", e.state("web"), e.state("gone2"), err)
	}
}

// cancelledSave is cancelled just after a save succeeded.
type cancelledSave struct {
	saveRecords
	cancel context.CancelFunc
}

func (r *cancelledSave) Saved(service, id string, state SnapshotState, detail string, stopped bool) error {
	r.cancel()
	return r.saveRecords.Saved(service, id, state, detail, stopped)
}

// A consumer that was stopped for its save, and is not removed any more, is
// started again, and reported back.
func TestCancelAfterAConsumerIsSaved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newStackEngine("vpn", "web")
	var log []string
	records := &cancelledSave{saveRecords{log: &log}, cancel}
	err := deployCut(ctx, t, e, map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn", Snapshot: dump()}}, DeployOptions{SavedData: SavedData{Snapshots: records}})
	if !errors.Is(err, context.Canceled) || e.state("vpn") != "old:running" || e.state("web") != "old:running" ||
		!slices.Equal(records.restarted, []string{"web"}) {
		t.Errorf("vpn %s, web %s, reported back %v: %v", e.state("vpn"), e.state("web"), records.restarted, err)
	}
}

// So is one that the engine does not remove.
func TestConsumerThatStaysIsStartedAgain(t *testing.T) {
	e := newStackEngine("vpn", "web")
	stays := errors.New("in use")
	e.fails["remove web"] = stays
	var log []string
	records := &saveRecords{log: &log}
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn", Snapshot: dump()}}, DeployOptions{SavedData: SavedData{Snapshots: records}})
	if !errors.Is(err, stays) || e.state("vpn") != "old:running" || e.state("web") != "old:running" ||
		!slices.Equal(records.restarted, []string{"web"}) {
		t.Errorf("vpn %s, web %s, reported back %v: %v", e.state("vpn"), e.state("web"), records.restarted, err)
	}
}

// restoring is a deployment that restores db, which web depends on.
func restoring(ctx context.Context, t *testing.T, e *stackEngine) (log []string, err error) {
	spec := dump()
	spec.Restore = []string{"load"}
	err = deployCut(ctx, t, e, map[string]*config.Service{"db": {Snapshot: spec}, "web": {DependsOn: []string{"db"}}}, DeployOptions{SavedData: SavedData{
		Snapshots: &saveRecords{log: &log}, Restores: &restoreRecords{log: &log}, Restore: map[string]Restore{"db": {SnapshotID: "snap", SkipSafety: true}}}})
	return log, err
}

// After a restore that failed the data is unknown: nothing is started on it.
func TestFailedRestoreLeavesItsServicesDown(t *testing.T) {
	e := newStackEngine("db", "web")
	e.exit = 1
	log, err := restoring(context.Background(), t, e)
	var failure *SnapshotError
	if !errors.As(err, &failure) || !failure.Restore || failure.State != SnapshotFailed {
		t.Fatal(err)
	}
	if e.state("db") != "gone" || e.state("web") != "old:exited" || !slices.Equal(log, []string{"note", "note failed"}) {
		t.Errorf("db %s, web %s, noted %v", e.state("db"), e.state("web"), log)
	}
}

// A cancel before a restore begins leaves everything as it was, and nothing
// recorded.
func TestCancelBeforeARestoreBegins(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newStackEngine("db", "web")
	e.at = func(op, _ string) {
		if op == "network" {
			cancel()
			time.Sleep(20 * time.Millisecond) // the deployment's clock learns of it a moment late
		}
	}
	log, err := restoring(ctx, t, e)
	if !errors.Is(err, context.Canceled) || e.state("db") != "old:running" || e.state("web") != "old:running" || len(log) > 0 {
		t.Errorf("db %s, web %s, noted %v: %v", e.state("db"), e.state("web"), log, err)
	}
}
