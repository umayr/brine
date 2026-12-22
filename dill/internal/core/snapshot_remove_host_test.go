package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// removalMarked keeps a removal's marker apart from a save's.
type removalMarked struct {
	*saveEngine
	removal map[string]string
}

func (e *removalMarked) InspectVolume(ctx context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if !strings.HasSuffix(name, "-remove") {
		return e.saveEngine.InspectVolume(ctx, name)
	}
	if e.removal == nil {
		return nil, nil
	}
	return &orchestrator.VolumeInfo{Name: name, Labels: e.removal}, nil
}
func (e *removalMarked) RemoveSnapshotMarker(ctx context.Context, name string) error {
	if !strings.HasSuffix(name, "-remove") {
		return e.saveEngine.RemoveSnapshotMarker(ctx, name)
	}
	e.removal = nil
	return nil
}

// A save gets past a host removal only once it is seen to have ended, and one
// refused leaves the service running.
func TestSaveAfterAHostRemoval(t *testing.T) {
	quickRuns(t)
	for name, test := range map[string]struct {
		runner  fakeRunner
		block   config.Snapshot
		refused bool
	}{
		"ended, then a host save":      {runner: fakeRunner{run: HostSucceeded, lookups: []HostRunState{HostStopped}}, block: config.Snapshot{Host: "zfs"}},
		"not seen to end":              {runner: fakeRunner{lookups: []HostRunState{HostUnknown}}, block: config.Snapshot{Host: "zfs"}, refused: true},
		"no record of it":              {runner: fakeRunner{lookupErr: errors.New("no")}, block: config.Snapshot{Host: "zfs"}, refused: true},
		"the block is a container now": {runner: fakeRunner{lookups: []HostRunState{HostUnknown}}, block: config.Snapshot{Image: "tool", Save: []string{"save"}}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			run, engine, _ := saveSetup(test.block)
			marked := &removalMarked{saveEngine: engine, removal: map[string]string{orchestrator.JobStackLabel: "app",
				orchestrator.JobNameLabel: "snapshot:db", orchestrator.SnapshotOperationLabel: "remove", orchestrator.SnapshotRunLabel: "old"}}
			test.runner.engine = engine
			run.engine, run.runner, run.request = marked, &test.runner, "request"
			err := run.save(context.Background(), "db")
			if !test.refused {
				if err != nil || marked.removal != nil {
					t.Fatal(err, marked.removal)
				}
				return
			}
			var failure *SnapshotError
			if !errors.As(err, &failure) || failure.Writing || !strings.Contains(failure.Detail, "volume rm") {
				t.Fatal(err)
			}
			if marked.removal == nil || strings.Contains(strings.Join(engine.log, " "), "stop old") {
				t.Fatal(marked.removal, engine.log)
			}
			if text := err.Error(); !strings.HasPrefix(text, `service "db" was not replaced: an earlier removal`) {
				t.Error(text)
			}
			// A restore says what it did not do.
			err = run.clearEarlier(context.Background(), "db", true)
			if err == nil || !strings.HasPrefix(err.Error(), `service "db" was not restored: an earlier removal`) {
				t.Error(err)
			}
		})
	}
}

// leftRuns is a record that says a host command may still be removing "a".
type leftRuns struct {
	SnapshotRecorder
	told [][]string
}

func (n *leftRuns) RemovalSent(string, string) (bool, error) { return true, nil }
func (n *leftRuns) RemovalsLeft(string) (map[string]string, error) {
	return map[string]string{"a": "run"}, nil
}
func (n *leftRuns) RemovalStopped(_ string, removed []string) error {
	n.told = append(n.told, removed)
	return nil
}

// Without a marker, only a run that is said to be running holds a save back.
func TestSettleRemovalWithoutItsMarker(t *testing.T) {
	quickRuns(t)
	for name, test := range map[string]struct {
		runner  fakeRunner
		refused bool
		removed []string
	}{
		"running":         {runner: fakeRunner{lookups: []HostRunState{HostRunning}}, refused: true},
		"running, deaf":   {runner: fakeRunner{cancelErr: errors.New("no"), lookups: []HostRunState{HostRunning}}, refused: true},
		"succeeded":       {runner: fakeRunner{lookups: []HostRunState{HostSucceeded}}, removed: []string{"a"}},
		"unknown":         {runner: fakeRunner{lookups: []HostRunState{HostUnknown}}},
		"no record of it": {runner: fakeRunner{lookupErr: errors.New("no")}},
	} {
		_, engine, _ := saveSetup(config.Snapshot{Host: "zfs"})
		test.runner.engine, engine.marker = engine, nil
		notes := &leftRuns{}
		err := SettleRemoval(context.Background(), &removalMarked{saveEngine: engine}, &test.runner, notes, "app", "db")
		if (err != nil) != test.refused || (len(notes.told) == 0) != test.refused {
			t.Error(name, err, notes.told)
		}
		if !test.refused && !slices.Equal(notes.told[0], test.removed) {
			t.Error(name, notes.told)
		}
	}
}
