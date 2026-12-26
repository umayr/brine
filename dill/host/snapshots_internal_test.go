//go:build linux || darwin

package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

func TestExpired(t *testing.T) {
	t.Parallel()
	now := time.Now()
	hour := config.GracePeriod(3600)
	record := func(id string, age time.Duration, state SnapshotState) SnapshotRecord {
		return SnapshotRecord{ID: id, Service: "db", State: state, Created: now.Add(-age)}
	}
	records := func() []SnapshotRecord {
		return []SnapshotRecord{record("a", 3*time.Hour, SnapshotSaved), record("b", 2*time.Hour, SnapshotSaved),
			record("c", time.Minute, SnapshotSaved), record("d", 0, SnapshotFailed)}
	}
	for name, test := range map[string]struct {
		keep config.SnapshotKeep
		want []string
	}{
		"count":  {config.SnapshotKeep{Count: 2}, []string{"a"}},
		"age":    {config.SnapshotKeep{Age: &hour}, []string{"b", "a"}},
		"either": {config.SnapshotKeep{Count: 2, Age: &hour}, []string{"b", "a"}},
	} {
		if got := expired(records(), "db", test.keep, now); !slices.Equal(got, test.want) {
			t.Error(name, got)
		}
	}
	// The newest saved one stays, whatever its age.
	old := []SnapshotRecord{record("a", 48*time.Hour, SnapshotSaved), record("b", time.Minute, SnapshotUnknown)}
	if got := expired(old, "db", config.SnapshotKeep{Age: &hour}, now); got != nil {
		t.Error(got)
	}
}

// Records outlive the Apply that wrote them, and one still "saving" with no
// request running reads as unknown.
func TestSnapshotRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	h := &Host{state: state}
	a := &applyRun{h: h, engine: &markEngine{}, stack: "app", engineID: "DAEMON", out: newEmitter("id", nil), byKey: map[string]*item{},
		req: ApplyRequest{RequestID: strings.Repeat("a", 32)}, ev: &evaluated{cfg: &config.DillConfig{Services: map[string]*config.Service{
			"db": {Image: "app", Snapshot: &config.Snapshot{Image: "tool"}}}}}}
	records := &snapshotRecords{a: a}
	first, err := records.Saving("db", "sha256:one")
	if err != nil || len(first) != 32 {
		t.Fatal(first, err)
	}
	it := a.byKey[key(Snapshot, first)]
	if it == nil || it.res.Verb != VerbSave || it.res.Resource.Service != "db" {
		t.Fatal(a.items)
	}
	if err := records.Saved("db", first, core.SnapshotSaved, "", true); err != nil || it.res.State != ResourceDone {
		t.Fatal(err, it.res)
	}
	a.req.RequestID = strings.Repeat("b", 32)
	second, err := records.Saving("db", "sha256:two")
	if err != nil || second == first {
		t.Fatal(second, err)
	}
	if err := records.Saved("db", second, core.SnapshotUnknown, "no answer", true); err != nil || a.byKey[key(Snapshot, second)].res.State != ResourceUnknown {
		t.Fatal(err)
	}
	file, err := h.readSnapshots("DAEMON", "app")
	if err != nil || len(file.Records) != 2 || file.Records[0].State != SnapshotSaved || file.Records[1].State != SnapshotUnknown ||
		file.Records[0].ImageID != "sha256:one" || file.Records[0].RequestID != strings.Repeat("a", 32) {
		t.Fatal(file.Records, err)
	}
	// Another stack and another engine have their own.
	for _, other := range [][2]string{{"DAEMON", "else"}, {"OTHER", "app"}} {
		if file, err := h.readSnapshots(other[0], other[1]); err != nil || file.Records != nil {
			t.Fatal(other, file, err)
		}
	}
}

func TestSnapshotSteps(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"db":  {Image: "app", Snapshot: &config.Snapshot{Image: "tool", SaveWhile: "running"}},
		"web": {Image: "app"},
	}}
	computed := func(kind plan.ChangeKind) *plan.Plan {
		return &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: kind}, {Service: "web", Kind: kind}}}
	}
	live := func(id string) []liveState {
		return []liveState{{Live: &orchestrator.LiveConfig{ImageID: id}}, {Live: &orchestrator.LiveConfig{ImageID: id}}}
	}
	same := observed{live: live("sha256:one"), created: map[string]string{"db": "one"}}
	other := observed{live: live("one"), created: map[string]string{"db": "two"}}
	skip := Request{SkipSnapshots: []string{"db"}}
	for name, test := range map[string]struct {
		kind    plan.ChangeKind
		request Request
		found   observed
		want    SnapshotAction // "" for no step
	}{
		"another image":              {plan.KindRecreate, Request{}, other, SnapshotSave},
		"an image still to pull":     {plan.KindRecreate, Request{}, observed{live: live("one")}, SnapshotSave},
		"the same image":             {plan.KindRecreate, Request{}, same, SnapshotNotNeeded},
		"the same, always pulled":    {plan.KindRecreate, Request{Pull: PullAlways}, same, SnapshotSave},
		"skipped":                    {plan.KindRecreate, skip, other, SnapshotSkip},
		"skipped with nothing to do": {plan.KindRecreate, skip, same, SnapshotNotNeeded},
		"nothing replaced":           {plan.KindNoop, Request{}, other, ""},
		"created, data ran on one": {plan.KindCreate, Request{},
			observed{lastImages: map[string]string{"db": "one"}, created: map[string]string{"db": "two"}}, SnapshotSave},
		"created for the first time": {plan.KindCreate, Request{}, observed{created: map[string]string{"db": "two"}}, SnapshotNotNeeded},
	} {
		steps := snapshotSteps(cfg, test.request, computed(test.kind), test.found)
		var got SnapshotAction
		if len(steps) == 1 {
			got = steps[0].Action
			want := ""
			switch {
			case name == "created for the first time":
				want = noEarlierImage
			case got == SnapshotNotNeeded:
				want = notNeeded
			}
			if steps[0].Detail != want {
				t.Error(name, steps[0].Detail)
			}
		}
		// "web" has no block and is never listed.
		if len(steps) > 1 || got != test.want {
			t.Error(name, steps)
		}
	}
	found := observed{live: live("one"), runs: map[string]bool{}}
	steps := snapshotSteps(cfg, Request{}, computed(plan.KindRecreate), found)
	if checks := snapshotChecks(cfg, Request{}, steps, &plan.Plan{}, found); len(checks) != 1 || checks[0].Status != CheckFail {
		t.Error("a save while running of a stopped service:", checks)
	}
	skipped := snapshotSteps(cfg, skip, computed(plan.KindRecreate), found)
	if snapshotChecks(cfg, Request{}, skipped, &plan.Plan{}, found) != nil {
		t.Error("skipped:", skipped)
	}
	for _, names := range [][]string{{"web"}, {"gone"}} {
		if checkSkips(cfg, Request{SkipSnapshots: names}) == nil {
			t.Error("took", names)
		}
	}
	if checkPins(Request{Action: Start, SkipSnapshots: []string{"db"}}) == nil {
		t.Error("took SkipSnapshots on start")
	}
}

// A stack without a block reads and writes nothing, and its digest holds
// nothing new.
func TestNoSnapshotBlock(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "app"}}}
	found := observed{}
	// Nor does it read anything but the records, when it starts no service.
	run, ctx := leftoverRun(t)
	if err := run.h.observeSnapshots(ctx, nil, "DAEMON", &evaluated{cfg: cfg, stack: "s"}, &plan.Plan{}, &found); err != nil || found.runs != nil {
		t.Fatal(err)
	}
	for _, value := range []any{cfg, Request{Action: Up}, Plan{}} {
		data, err := json.Marshal(value)
		if err != nil || strings.Contains(strings.ToLower(string(data)), "snapshot") {
			t.Error(string(data), err)
		}
	}
	with := &config.Service{Image: "app", Snapshot: &config.Snapshot{Image: "tool", Save: []string{"x"}}}
	a, err := config.ServiceConfigHash("s", "web", cfg.Services["web"])
	b, err2 := config.ServiceConfigHash("s", "web", with)
	if err != nil || err2 != nil || a != b {
		t.Fatal("the block changes the config hash")
	}
}

func TestSnapshotTimeoutAndLeftoverChecks(t *testing.T) {
	t.Parallel()
	long := config.GracePeriod(3600)
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"db": {Image: "app", Snapshot: &config.Snapshot{Image: "tool", Timeout: &long}}}}
	steps := []SnapshotStep{{Service: "db", Action: SnapshotSave}}
	found := observed{stack: "s", left: map[string]*leftover{"db": {service: "db", container: "x"}}}
	computed := &plan.Plan{Changes: []plan.Change{{Service: "db", Kind: plan.KindNoop}}}
	// The default bounds a request that names none.
	for timeout, want := range map[time.Duration]string{0: defaultTimeout.String(), time.Minute: "1m0s"} {
		checks := snapshotChecks(cfg, Request{Timeout: timeout}, steps, computed, found)
		if len(checks) != 1 || checks[0].Status != CheckUnknown || !strings.Contains(checks[0].Detail, "1h0m0s") || !strings.Contains(checks[0].Detail, want) {
			t.Error(timeout, checks)
		}
	}
	if checks := snapshotChecks(cfg, Request{Timeout: 2 * time.Hour}, steps, computed, found); checks != nil {
		t.Error(checks)
	}
	// Without a save to stop it, what was left running refuses the start.
	if checks := snapshotChecks(cfg, Request{}, nil, computed, found); len(checks) != 1 || checks[0].Status != CheckFail {
		t.Error(checks)
	}
}

// Each step of the plan is a resource: a save takes its ID when it starts, one
// that turns out not to be needed says so, and one never reached does not read
// as done.
func TestSnapshotItems(t *testing.T) {
	t.Parallel()
	step := func(service string, action SnapshotAction) SnapshotStep {
		return SnapshotStep{Service: service, Action: action}
	}
	a := &applyRun{ev: &evaluated{cfg: &config.DillConfig{}}, final: &plan.Plan{}, out: newEmitter("id", nil),
		steps: []SnapshotStep{step("same", SnapshotNotNeeded), step("out", SnapshotSkip), step("pulled", SnapshotSave), step("unreached", SnapshotSave)}}
	a.build()
	state := func(name string) ResourceState { return a.byKey[key(Snapshot, name)].res.State }
	(&snapshotRecords{a: a}).NotNeeded("pulled")
	for name, want := range map[string]ResourceState{"same": ResourceNotNeeded, "out": ResourceSkipped,
		"pulled": ResourceNotNeeded, "unreached": ResourceNotAttempted} {
		if state(name) != want {
			t.Error(name, state(name))
		}
	}
	a.settle(errors.New("another failed"), OutcomeFailed, ReasonEngineError, "")
	if state("unreached") != ResourceNotAttempted {
		t.Error(state("unreached"))
	}
	a.settle(nil, OutcomeSucceeded, "", "")
	if state("unreached") != ResourceNotNeeded {
		t.Error("a save that never ran reads as", state("unreached"))
	}
}
