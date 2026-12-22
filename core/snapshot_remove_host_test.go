package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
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
		})
	}
}
