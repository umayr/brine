package web

import (
	"strings"
	"testing"
	"time"
)

var (
	derivedAt   = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	derivedRevA = strings.Repeat("a", 64)
	derivedRevB = strings.Repeat("b", 64)
)

func derivedAttempt(action string, state attemptState, rev string, age time.Duration) deployAttempt {
	started := derivedAt.Add(-age)
	a := deployAttempt{Action: action, Revision: rev, State: state, StartedAt: started, Effects: "none"}
	if state != attemptPending {
		a.FinishedAt = started.Add(time.Second)
	}
	return a
}

func TestDeriveDeployed(t *testing.T) {
	const pending = 15 * time.Minute
	tests := []struct {
		name     string
		attempts []deployAttempt // newest first
		state    deployedState
		rev      string
	}{
		{"no records", nil, deployedNever, ""},
		{"success advances", []deployAttempt{derivedAttempt("deploy", attemptOK, derivedRevB, time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedAt, derivedRevB},
		{"failure keeps previous", []deployAttempt{derivedAttempt("deploy", attemptError, derivedRevB, time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedAt, derivedRevA},
		{"failure only is never", []deployAttempt{derivedAttempt("deploy", attemptError, derivedRevB, time.Hour)}, deployedNever, ""},
		{"unknown does not advance", []deployAttempt{derivedAttempt("deploy", attemptUnknown, derivedRevB, time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedUnknown, ""},
		{"stale pending is unknown", []deployAttempt{derivedAttempt("deploy", attemptPending, derivedRevB, time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedUnknown, ""},
		{"recent pending keeps the old revision as history", []deployAttempt{derivedAttempt("deploy", attemptPending, derivedRevB, time.Minute), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedAt, derivedRevA},
		{"later success resolves unknown", []deployAttempt{derivedAttempt("deploy", attemptOK, derivedRevB, time.Hour), derivedAttempt("deploy", attemptUnknown, derivedRevA, 2*time.Hour)}, deployedAt, derivedRevB},
		{"success without a retained revision is unknown", []deployAttempt{derivedAttempt("deploy", attemptOK, "", time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedUnknown, ""},
		{"other actions are ignored", []deployAttempt{derivedAttempt("restart", attemptUnknown, "", time.Minute), derivedAttempt("stop", attemptOK, "", time.Minute), derivedAttempt("deploy", attemptOK, derivedRevA, time.Hour)}, deployedAt, derivedRevA},
		{"teardown removes", []deployAttempt{derivedAttempt("teardown", attemptOK, "", time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedRemoved, ""},
		{"down unknown is unknown", []deployAttempt{derivedAttempt("down", attemptUnknown, "", time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedUnknown, ""},
		{"failed teardown keeps marker", []deployAttempt{derivedAttempt("teardown", attemptError, "", time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, deployedAt, derivedRevA},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveDeployed(tc.attempts, derivedAt, pending)
			if got.State != tc.state || got.Revision != tc.rev {
				t.Fatalf("got %+v, want state %s revision %q", got, tc.state, tc.rev)
			}
			if got.State == deployedUnknown && got.Reason == "" {
				t.Fatal("unknown must explain itself")
			}
		})
	}
}

func TestDeriveDeployedFlags(t *testing.T) {
	const pending = 15 * time.Minute
	got := deriveDeployed([]deployAttempt{derivedAttempt("deploy", attemptPending, derivedRevB, time.Minute), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, derivedAt, pending)
	if !got.InProgress || got.InProgressAction != "deploy" || got.Revision != derivedRevA {
		t.Fatalf("in progress: %+v", got)
	}
	got = deriveDeployed([]deployAttempt{derivedAttempt("deploy", attemptPending, derivedRevB, time.Hour), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, derivedAt, pending)
	if got.InProgress || got.State != deployedUnknown {
		t.Fatalf("a stale pending is unknown, not in progress: %+v", got)
	}
	got = deriveDeployed([]deployAttempt{derivedAttempt("deploy", attemptError, derivedRevB, time.Minute), derivedAttempt("deploy", attemptOK, derivedRevA, 2*time.Hour)}, derivedAt, pending)
	if !got.LastFailed || got.Revision != derivedRevA || got.InProgress {
		t.Fatalf("failed: %+v", got)
	}
	got = deriveDeployed([]deployAttempt{derivedAttempt("deploy", attemptOK, derivedRevB, time.Minute), derivedAttempt("deploy", attemptError, derivedRevA, 2*time.Hour)}, derivedAt, pending)
	if got.LastFailed {
		t.Fatalf("an older failure is not the last deploy: %+v", got)
	}
}

// A failure before any change keeps the earlier marker; one that changed the
// target, partly or wholly, does not, because the target no longer matches it.
func TestDeriveDeployedUsesReportedEffects(t *testing.T) {
	prior := derivedAttempt("deploy", attemptOK, derivedRevB, 2*time.Hour)
	failed := func(effects string) deployAttempt {
		a := derivedAttempt("deploy", attemptError, derivedRevA, time.Hour)
		a.Effects = effects
		return a
	}
	if got := deriveDeployed([]deployAttempt{failed("none"), prior}, derivedAt, time.Minute); got.State != deployedAt || got.Revision != derivedRevB || !got.LastFailed {
		t.Fatalf("failed before changes: %+v", got)
	}
	for _, effects := range []string{"partial", "complete"} {
		if got := deriveDeployed([]deployAttempt{failed(effects), prior}, derivedAt, time.Minute); got.State != deployedUnknown {
			t.Fatalf("failed with effects %s kept the marker: %+v", effects, got)
		}
	}
}
