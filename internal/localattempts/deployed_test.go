package localattempts

import (
	"strings"
	"testing"
	"time"
)

var (
	t0   = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	revA = strings.Repeat("a", 64)
	revB = strings.Repeat("b", 64)
)

func rec(action string, state State, rev string, age time.Duration) Record {
	started := t0.Add(-age)
	r := Record{ID: strings.Repeat("0", 32), Input: Input{Action: action, SourceRevision: rev}, State: state, StartedAt: started}
	if state != Pending {
		r.FinishedAt = started.Add(time.Second)
	}
	return r
}

func TestDeriveDeployed(t *testing.T) {
	const pending = 15 * time.Minute
	tests := []struct {
		name    string
		records []Record // newest first
		state   DeployedState
		rev     string
	}{
		{"no records", nil, DeployedNever, ""},
		{"success advances", []Record{rec("deploy", ReturnedOK, revB, time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedRevision, revB},
		{"failure keeps previous", []Record{rec("deploy", ReturnedError, revB, time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedRevision, revA},
		{"failure only is never", []Record{rec("deploy", ReturnedError, revB, time.Hour)}, DeployedNever, ""},
		{"unknown does not advance", []Record{rec("deploy", Unknown, revB, time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedUnknown, ""},
		{"stale pending is unknown", []Record{rec("deploy", Pending, revB, time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedUnknown, ""},
		{"recent pending keeps the old revision as history", []Record{rec("deploy", Pending, revB, time.Minute), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedRevision, revA},
		{"later success resolves unknown", []Record{rec("deploy", ReturnedOK, revB, time.Hour), rec("deploy", Unknown, revA, 2*time.Hour)}, DeployedRevision, revB},
		{"success without a retained revision is unknown", []Record{rec("deploy", ReturnedOK, "", time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedUnknown, ""},
		{"other actions are ignored", []Record{rec("restart", Unknown, "", time.Minute), rec("stop", ReturnedOK, "", time.Minute), rec("deploy", ReturnedOK, revA, time.Hour)}, DeployedRevision, revA},
		{"teardown removes", []Record{rec("teardown", ReturnedOK, "", time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedRemoved, ""},
		{"down unknown is unknown", []Record{rec("down", Unknown, "", time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedUnknown, ""},
		{"failed teardown keeps marker", []Record{rec("teardown", ReturnedError, "", time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, DeployedRevision, revA},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveDeployed(tc.records, t0, pending)
			if got.State != tc.state || got.Revision != tc.rev {
				t.Fatalf("got %+v, want state %s revision %q", got, tc.state, tc.rev)
			}
			if got.State == DeployedUnknown && got.Reason == "" {
				t.Fatal("unknown must explain itself")
			}
		})
	}
}

func TestDeriveDeployedFlags(t *testing.T) {
	const pending = 15 * time.Minute
	got := DeriveDeployed([]Record{rec("deploy", Pending, revB, time.Minute), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, t0, pending)
	if !got.InProgress || got.InProgressAction != "deploy" || got.Revision != revA {
		t.Fatalf("in progress: %+v", got)
	}
	got = DeriveDeployed([]Record{rec("deploy", Pending, revB, time.Hour), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, t0, pending)
	if got.InProgress || got.State != DeployedUnknown {
		t.Fatalf("a stale pending is unknown, not in progress: %+v", got)
	}
	got = DeriveDeployed([]Record{rec("deploy", ReturnedError, revB, time.Minute), rec("deploy", ReturnedOK, revA, 2*time.Hour)}, t0, pending)
	if !got.LastFailed || got.Revision != revA || got.InProgress {
		t.Fatalf("failed: %+v", got)
	}
	got = DeriveDeployed([]Record{rec("deploy", ReturnedOK, revB, time.Minute), rec("deploy", ReturnedError, revA, 2*time.Hour)}, t0, pending)
	if got.LastFailed {
		t.Fatalf("an older failure is not the last deploy: %+v", got)
	}
}

func TestDeployedUsesReportedEffects(t *testing.T) {
	now := time.Now()
	deploy := func(state State, op *Operation) Record {
		return Record{Input: Input{Action: "deploy", SourceRevision: strings.Repeat("a", 64)}, State: state, StartedAt: now, FinishedAt: now, Operation: op}
	}
	prior := deploy(ReturnedOK, &Operation{Outcome: "succeeded", Effects: "complete"})
	prior.Input.SourceRevision = strings.Repeat("b", 64)
	// A failure before any change keeps the earlier marker; one after a partial
	// change does not, because the target no longer matches it.
	got := DeriveDeployed([]Record{deploy(ReturnedError, &Operation{Outcome: "failed", Effects: "none"}), prior}, now, time.Hour)
	if got.State != DeployedRevision || got.Revision != prior.Input.SourceRevision || !got.LastFailed {
		t.Fatalf("failed before changes: %+v", got)
	}
	got = DeriveDeployed([]Record{deploy(ReturnedError, &Operation{Outcome: "failed", Effects: "partial"}), prior}, now, time.Hour)
	if got.State != DeployedUnknown {
		t.Fatalf("failed after partial changes: %+v", got)
	}
	for _, op := range []*Operation{{Outcome: "failed", Effects: "complete"}, {Outcome: "cancelled", Effects: "complete"}, {Outcome: "cancelled", Effects: "partial"}} {
		got = DeriveDeployed([]Record{deploy(ReturnedError, op), prior}, now, time.Hour)
		if got.State != DeployedUnknown {
			t.Fatalf("%s with effects %s kept the marker: %+v", op.Outcome, op.Effects, got)
		}
	}
	got = DeriveDeployed([]Record{deploy(ReturnedError, &Operation{Outcome: "cancelled", Effects: "none"}), prior}, now, time.Hour)
	if got.State != DeployedRevision {
		t.Fatalf("cancelled before changes: %+v", got)
	}
	// A success that was not recorded as clean never advances the marker.
	got = DeriveDeployed([]Record{deploy(ReturnedOK, &Operation{Outcome: "succeeded", Effects: "partial"}), prior}, now, time.Hour)
	if got.State != DeployedUnknown {
		t.Fatalf("contradictory success: %+v", got)
	}
	got = DeriveDeployed([]Record{deploy(ReturnedOK, &Operation{Outcome: "succeeded", Effects: "none"}), prior}, now, time.Hour)
	if got.State != DeployedRevision || got.Revision != strings.Repeat("a", 64) {
		t.Fatalf("clean success: %+v", got)
	}
}

func TestOperationSummaryNamesAContradiction(t *testing.T) {
	op := &Operation{Outcome: "succeeded", Effects: "complete"}
	if got := op.Summary(ReturnedOK); !strings.Contains(got, "every attempted change") {
		t.Errorf("clean success: %q", got)
	}
	got := op.Summary(Unknown)
	if !strings.Contains(got, "contradicts it") || !strings.Contains(got, "unknown") || strings.Contains(got, "every attempted change") {
		t.Errorf("contradicted success: %q", got)
	}
	if got := (&Operation{Outcome: "unknown", Effects: "unknown"}).Summary(Unknown); strings.Contains(got, "contradicts") {
		t.Errorf("a reported unknown is not a contradiction: %q", got)
	}
}
