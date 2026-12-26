package main

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// --delete-volumes is off by default, names each volume before anything is
// done, and deletes none while a container of the stack is left.
func TestTeardownDeleteVolumes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		stdin   string
		failure error
		users   []orchestrator.StoredUser
		deleted bool
		want    string
	}{
		{name: "off by default", args: []string{"teardown", "--yes"}},
		{name: "declined", args: []string{"teardown", "--delete-volumes"}, stdin: "n\n", want: "DELETE volume vol and its data, which cannot be undone"},
		{name: "dry run", args: []string{"teardown", "--delete-volumes", "--dry-run"}, want: "would DELETE volume vol"},
		{name: "confirmed", args: []string{"teardown", "--delete-volumes", "--yes"}, deleted: true, want: "volume removed"},
		{name: "in use", args: []string{"teardown", "--delete-volumes", "--yes"}, users: []orchestrator.StoredUser{{ID: "one", Name: "holder"}}, want: "volume kept: in use by holder"},
		{name: "a container stays", args: []string{"teardown", "--delete-volumes", "--yes"}, failure: errors.New("denied"), want: "volume kept: not attempted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: tc.failure, users: tc.users}
			f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
			cfg := testConfig()
			cfg.Volumes = map[string]config.VolumeDeclaration{"vol": {Ownership: config.VolumeManaged, Name: "vol"}}
			withTestRuntime(t, f, cfg, func() {
				stdout, stderr, _ := captureCommand(t, tc.stdin, func() error { return run(tc.args) })
				if got := slices.Contains(f.calls, "volume vol"); got != tc.deleted {
					t.Errorf("volume deleted %t: %v", got, f.calls)
				}
				if !strings.Contains(stdout+stderr, tc.want) {
					t.Errorf("want %q in %q %q", tc.want, stdout, stderr)
				}
			})
		})
	}
}

// hookedEngine runs hook as a volume is deleted.
type hookedEngine struct {
	*failingLifecycleEngine
	hook func(name string)
}

func (e hookedEngine) DeleteVolume(ctx context.Context, name string) (string, error) {
	e.hook(name)
	return "", nil
}

// The journal says of each volume, while it is being deleted, that what happened
// to it is not known, and of those before it that they are gone; the request is
// named so that it can be looked up.
func TestRemoveOwnedRecordsEachVolume(t *testing.T) {
	dir, _ := agentFolder(t)
	state, err := coordination.Open(openContext(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	out := captureHostLockOutput(t)
	cfg := testConfig()
	cfg.Volumes = map[string]config.VolumeDeclaration{"a": {Ownership: config.VolumeManaged, Name: "one"}, "b": {Ownership: config.VolumeManaged, Name: "two"}}
	var during []string
	f := &failingLifecycleEngine{fakeEngine: newFakeEngine()}
	engine := hookedEngine{f, func(name string) {
		id := regexp.MustCompile(`request ([0-9a-f]{32})`).FindStringSubmatch(out.String())
		if id == nil {
			t.Fatal("the request is not named: " + out.String())
		}
		record, err := state.Lookup(openContext(t), id[1])
		if err != nil {
			t.Fatal(err)
		}
		if name == "two" {
			during = []string{record.Resources[1].State, record.Resources[2].State} // after the network
		}
	}}
	review, err := core.ReviewRemoval(openContext(t), engine, core.RemovalRequest{Action: core.RemovalTeardown, Stack: "app", Config: cfg, DeleteVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	steps := &printedRemoval{stack: "app"}
	if err := steps.record(hostStack{state: state, engineID: "sha256:" + strings.Repeat("a", 64)}, review.Owned); err != nil {
		t.Fatal(err)
	}
	if err := steps.finish(review.Run(openContext(t), engine, engine, steps)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(during, []string{"done", "unknown"}) {
		t.Fatal(during)
	}
}

// A dry run reads the recorded snapshots, so it keeps what the real run keeps.
func TestTeardownDryRunReadsRecordedSnapshots(t *testing.T) {
	dir, marker := agentFolder(t)
	state, err := coordination.Open(openContext(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	f := &failingLifecycleEngine{fakeEngine: newFakeEngine()}
	engine := dryEngine{f, &markerEngine{markers: []orchestrator.StateMarker{marker}, daemonID: "DAEMON"}}
	id, err := engineIdentity(openContext(t), engine, "docker")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.WriteSnapshots(id, "app", []byte(`{"records":[{"state":"saved"}]}`)); err != nil {
		t.Fatal(err)
	}
	withTestRuntime(t, engine, testConfig(), func() {
		stdout, stderr, err := captureCommand(t, "", func() error { return run([]string{"teardown", "--delete-volumes", "--dry-run"}) })
		if !strings.Contains(stdout, "would keep volume vol: no service mounts it") {
			t.Fatal(stdout, stderr, err)
		}
	})
}

// dryEngine is the lifecycle fake with a state marker.
type dryEngine struct {
	*failingLifecycleEngine
	marker *markerEngine
}

func (e dryEngine) StateMarkers(ctx context.Context) ([]orchestrator.StateMarker, error) {
	return e.marker.StateMarkers(ctx)
}
func (e dryEngine) EnsureStateMarker(context.Context, orchestrator.StateMarker) error { return nil }
func (e dryEngine) Identity(ctx context.Context) (string, string, uint32, error) {
	return e.marker.Identity(ctx)
}

// The warning about a volume stands beside its name.
func TestOwnedSummaryShowsTheWarning(t *testing.T) {
	t.Parallel()
	got := ownedSummary([]orchestrator.Owned{{Kind: "volume", Name: "data", Note: "may hold this stack's stored snapshots"}})
	if len(got) != 1 || !strings.Contains(got[0], "data") || !strings.Contains(got[0], "(may hold this stack's stored snapshots)") {
		t.Fatalf("%q", got)
	}
}
