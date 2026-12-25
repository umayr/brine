package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

var hostRecordSeq int

// revID is a made-up revision of a deploy record.
func revID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

// hostRecord is a deploy record sent ago before now, as the service saves it.
func hostRecord(host string, action hostdeploy.Action, outcome hostdeploy.Outcome, source, rev string, ago time.Duration, result string) *hostdeploy.Record {
	hostRecordSeq++
	sent := time.Now().UTC().Add(-ago)
	rec := &hostdeploy.Record{
		Version: 1, RequestID: fmt.Sprintf("%032x", hostRecordSeq), Stack: "demo", Host: host, Action: action,
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, Source: source, Revision: rev,
		State: hostdeploy.StateRecorded, Outcome: outcome,
	}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	if result != "" {
		rec.Result = json.RawMessage(result)
	}
	return rec
}

// Declined, fenced, reviewed, stop, start and restart records changed nothing
// that counts, and records for another host are not this stack's.
func TestHostAttemptsInLedgerTerms(t *testing.T) {
	ws := func(action hostdeploy.Action, outcome hostdeploy.Outcome, ago time.Duration, result string) *hostdeploy.Record {
		return hostRecord("local", action, outcome, "workspace", "", ago, result)
	}
	reviewed := ws("up", "", time.Minute, "")
	reviewed.State = hostdeploy.StateReviewed
	fenced := ws("up", "failed", time.Minute, "")
	fenced.Fenced = true
	old := ws("up", "", 2*time.Hour, "")
	old.SentAt = nil // made before records kept when they were sent
	recs := []*hostdeploy.Record{
		reviewed, fenced, old,
		ws("up", "declined", time.Minute, ""),
		ws("stop", "succeeded", time.Minute, ""),
		hostRecord("h1", "up", "succeeded", "workspace", "", time.Minute, ""),
		ws("up", "running", time.Minute, ""),
		ws("up", "succeeded", time.Hour, ""),
		hostRecord("local", "up", "succeeded", "git", "abc1234", time.Hour, ""),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"not_attempted"},{"verb":"network","state":"kept"}]}`),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"done"},{"verb":"create","state":"not_attempted"}]}`),
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"recreate","state":"failed"}]}`),
		ws("up", "cancelled", time.Hour, `{"outcome":"cancelled","resources":[{"verb":"create","state":"unknown"}]}`),
		ws("up", "failed", time.Hour, ""),
		ws("up", "unknown", time.Hour, ""),
		ws("down", "succeeded", time.Hour, ""),
		ws("teardown", "succeeded", time.Hour, ""),
		ws("teardown", "unknown", time.Hour, ""),
		ws("restart", "succeeded", time.Hour, ""),
		// Steps Dill names as left out or with nothing to do changed nothing.
		ws("up", "failed", time.Hour, `{"outcome":"failed","resources":[{"verb":"create","state":"not_attempted"},{"verb":"save","state":"not_needed"},{"verb":"save","state":"skipped"}]}`),
	}
	got := hostAttempts(recs, "local")
	type want struct {
		action  string
		state   attemptState
		effects string
	}
	wants := []want{
		{"deploy", attemptPending, ""},
		{"deploy", attemptPending, ""},
		{"deploy", attemptOK, ""},
		{"deploy", attemptOK, ""},
		{"deploy", attemptError, "none"},
		{"deploy", attemptError, "partial"},
		{"deploy", attemptError, "partial"}, // a failed resource may have changed the engine
		{"deploy", attemptUnknown, "unknown"},
		{"deploy", attemptUnknown, "unknown"},
		{"deploy", attemptUnknown, ""},
		{"down", attemptOK, ""},
		{"teardown", attemptOK, ""},
		{"teardown", attemptUnknown, ""},
		{"deploy", attemptError, "none"},
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d records: %+v", len(got), got)
	}
	for i, w := range wants {
		a := got[i]
		if a.Action != w.action || a.State != w.state || a.Effects != w.effects {
			t.Errorf("%d: got %s %d %q, want %+v", i, a.Action, a.State, a.Effects, w)
		}
	}
	if !got[0].StartedAt.Equal(old.CreatedAt) || !got[1].StartedAt.Equal(*recs[6].SentAt) {
		t.Error("a record starts when it was sent, or when it was made if that was not kept")
	}
}

// The state is read from the deploy records of this stack on one host.
func TestDeployStateReadsTheDeployRecords(t *testing.T) {
	stack := &store.Stack{Name: "demo", CreatedAt: time.Now().Add(-24 * time.Hour)}
	dir := t.TempDir()
	records := hostdeploy.NewStore(dir)
	mine := hostRecord("local", "up", "succeeded", "workspace", "", time.Hour, "")
	for _, rec := range []*hostdeploy.Record{mine, hostRecord("h1", "up", "unknown", "workspace", "", time.Minute, "")} {
		if err := records.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{}
	enableDeploys(t, h, hostdeploy.New(nil, records, nil), false)
	if d, err := h.deployState(stack, "local"); err != nil || d.State != deployedAt || d.Last.RequestID != mine.RequestID {
		t.Fatalf("got %+v %v", d, err)
	}
	recreated := &store.Stack{Name: "demo", CreatedAt: time.Now()}
	if d, err := h.deployState(recreated, "local"); err != nil || d.State != deployedNever {
		t.Fatalf("records of an earlier stack of the same name: %+v %v", d, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.deployState(stack, "local"); err == nil {
		t.Fatal("unreadable deploy records were read")
	}
}
