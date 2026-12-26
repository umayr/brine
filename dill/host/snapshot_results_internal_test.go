//go:build linux || darwin

package host

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
)

func openState(t *testing.T, ctx context.Context, dir string) *coordination.State {
	t.Helper()
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	return state
}

// flags is what a result says of each snapshot.
func flags(result Result) map[string][2]bool {
	out := map[string][2]bool{}
	for _, r := range result.Resources {
		out[r.Resource.Service] = [2]bool{r.Stopped, r.Restarted}
	}
	return out
}

// Stopped and Restarted are in the journal as soon as they are known, and are
// read back the same by Status, after the process, and by a repeated request.
func TestSnapshotResultFlags(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h := &Host{state: openState(t, ctx, dir)}
	id := strings.Repeat("a", 32)
	pending, _, err := h.state.Admit(ctx, id, "fingerprint", "DAEMON", "app", string(Up))
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	if err := pending.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pending.Start(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.DillConfig{Services: map[string]*config.Service{}}
	a := &applyRun{h: h, engine: &markEngine{}, stack: "app", engineID: "DAEMON", out: newEmitter(id, nil), byKey: map[string]*item{}, pending: pending,
		started: true, req: ApplyRequest{RequestID: id, Request: Request{Action: Up}}, ev: &evaluated{cfg: cfg}}
	records := &snapshotRecords{a: a}
	save := func(service string, state core.SnapshotState, stopped bool) {
		t.Helper()
		cfg.Services[service] = &config.Service{Snapshot: &config.Snapshot{Image: "tool"}}
		run, err := records.Saving(service, "")
		if err != nil {
			t.Fatal(err)
		}
		if state != "" {
			if err := records.Saved(service, run, state, "why", stopped); err != nil {
				t.Fatal(err)
			}
		}
	}
	restore := func(service string) {
		t.Helper()
		cfg.Services[service] = &config.Service{Snapshot: &config.Snapshot{Image: "tool"}}
		a.with(func() {
			it := a.addItem(Resource{Kind: Snapshot, Name: "snap-" + service, Service: service}, VerbRestore)
			a.byKey[restoreKey(service)] = it
		})
		if _, err := records.Restoring(service, "snap", ""); err != nil {
			t.Fatal(err)
		}
	}

	save("saved", core.SnapshotSaved, true)
	save("failed", core.SnapshotFailed, true)
	save("unknown", core.SnapshotUnknown, true)
	save("writing", core.SnapshotUnknown, false)
	save("unsettled", "", false) // a host command not confirmed stopped: never Saved
	restore("restored")
	if err := records.Restored("restored"); err != nil {
		t.Fatal(err)
	}
	restore("abandoned")
	if err := records.Abandoned("abandoned", "why", true); err != nil {
		t.Fatal(err)
	}
	restore("lost")
	records.Failed("lost", core.SnapshotFailed, "why", true)
	restore("running")
	records.Failed("running", core.SnapshotUnknown, "why", false)
	// The safety save succeeded and its restore did not.
	save("both", core.SnapshotSaved, true)
	restore("both")
	if err := records.Abandoned("both", "why", true); err != nil {
		t.Fatal(err)
	}
	restore("dependents")
	if err := records.Abandoned("dependents", strings.Repeat("x", MaxDetailBytes), true); err != nil {
		t.Fatal(err)
	}

	// Core says it of every service it stopped, the successful ones too.
	for _, service := range []string{"saved", "failed", "unknown", "abandoned", "both"} {
		records.Restarted(service, true, nil)
	}
	records.Restarted("dependents", false, []string{"web", "worker"})

	want := map[string][2]bool{
		"saved": {true, false}, "failed": {true, true}, "unknown": {true, true}, "writing": {false, false},
		"unsettled": {false, false}, "restored": {true, false}, "abandoned": {true, true}, "lost": {true, false},
		"running": {false, false}, "dependents": {true, false},
	}
	check := func(when string, got Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(when, err)
		}
		var both [][2]bool
		for _, r := range got.Resources {
			if r.Resource.Service == "both" {
				both = append(both, [2]bool{r.Stopped, r.Restarted})
			}
			if r.Resource.Service == "dependents" && (!strings.HasSuffix(r.Detail, "; not started again: web, worker") || len(r.Detail) > MaxDetailBytes) {
				t.Error(when, "detail:", len(r.Detail), r.Detail[len(r.Detail)-50:])
			}
		}
		// The save that succeeded, then the restore that did not.
		if !slices.Equal(both, [][2]bool{{true, false}, {true, true}}) {
			t.Error(when, "both:", both)
		}
		rest := flags(got)
		delete(rest, "both")
		if !reflect.DeepEqual(rest, want) {
			t.Error(when, rest)
		}
	}
	// Before Finish: a kill now keeps what was proven.
	got, err := h.Status(ctx, id)
	check("running", got, err)
	finished, err := pending.Finish(string(OutcomeFailed), string(ReasonSnapshotFailed), a.records(), 0)
	applied, err2 := result(finished, err)
	check("result", applied, err2)
	got, err = h.Status(ctx, id)
	check("status", got, err)
	later := &Host{state: openState(t, ctx, dir)}
	got, err = later.Status(ctx, id)
	check("after the process", got, err)
	repeat, rec, err := later.state.Admit(ctx, id, "fingerprint", "DAEMON", "app", string(Up))
	if repeat != nil || err != nil {
		t.Fatal(repeat, err)
	}
	got, err = result(rec, nil)
	check("repeated", got, err)
}

// A step the process ended in proves nothing.
func TestSnapshotResultFlagsInterrupted(t *testing.T) {
	t.Parallel()
	a := &applyRun{}
	a.items = []*item{{begun: true, res: ResourceResult{Resource: Resource{Kind: Snapshot}, State: ResourceNotAttempted}}}
	got := a.records()
	if got[0].Reason != string(ReasonInterrupted) || got[0].Stopped || got[0].Restarted {
		t.Fatal(got)
	}
}

// A record as v0.30.0 wrote it is read, and one of ours that proves nothing has
// nothing such a version does not know.
func TestOlderRecord(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h := &Host{state: openState(t, ctx, dir)}
	id := strings.Repeat("b", 32)
	old := `{"version":"dill.request/1","id":"` + id + `","fingerprint":"f","engine":"DAEMON","stack":"app","action":"up",` +
		`"phase":"finished","outcome":"succeeded","resources":[{"kind":"container","name":"app_web","service":"web",` +
		`"verb":"create","state":"done","containerId":"c","imageId":"i"}],"events":3}`
	path := filepath.Join(dir, "request-"+id+".json")
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := h.Status(ctx, id)
	if err != nil || len(got.Resources) != 1 || got.Resources[0].State != ResourceDone || got.Resources[0].Stopped || got.Resources[0].Restarted {
		t.Fatal(got, err)
	}
	other := strings.Repeat("c", 32)
	pending, _, err := h.state.Admit(ctx, other, "f", "DAEMON", "app", "up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pending.Finish(string(OutcomeDeclined), "", []coordination.RequestResource{{Kind: "snapshot", Name: "db", Verb: "save"}}, 0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "request-"+other+".json"))
	if err != nil || strings.Contains(string(data), "stopped") || strings.Contains(string(data), "restarted") {
		t.Fatal(string(data), err)
	}
}
