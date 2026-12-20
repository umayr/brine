package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

var hostRecordSeq int

// hostRecord is a deploy record sent ago before now, as the service saves it.
func hostRecord(host, action, outcome, source, rev string, ago time.Duration, result string) *hostdeploy.Record {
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

// One rule decides from both kinds of record. Declined, fenced, reviewed, stop,
// start and restart records changed nothing that counts, records for another host are not
// this stack's, and a revision comes only from a workspace record.
func TestHostAttemptsInLedgerTerms(t *testing.T) {
	ws := func(action, outcome string, ago time.Duration, result string) *hostdeploy.Record {
		return hostRecord("local", action, outcome, "workspace", revID(2), ago, result)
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
		hostRecord("h1", "up", "succeeded", "workspace", revID(2), time.Minute, ""),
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
	}
	got := hostAttempts(recs, "local")
	type want struct {
		action  string
		state   localattempts.State
		rev     string
		effects string
	}
	wants := []want{
		{"deploy", localattempts.Pending, revID(2), ""},
		{"deploy", localattempts.Pending, revID(2), ""},
		{"deploy", localattempts.ReturnedOK, revID(2), ""},
		{"deploy", localattempts.ReturnedOK, "", ""},
		{"deploy", localattempts.ReturnedError, revID(2), "none"},
		{"deploy", localattempts.ReturnedError, revID(2), "partial"},
		{"deploy", localattempts.ReturnedError, revID(2), "partial"}, // a failed resource may have changed the engine
		{"deploy", localattempts.Unknown, revID(2), "unknown"},
		{"deploy", localattempts.Unknown, revID(2), "unknown"},
		{"deploy", localattempts.Unknown, revID(2), ""},
		{"down", localattempts.ReturnedOK, revID(2), ""},
		{"teardown", localattempts.ReturnedOK, revID(2), ""},
		{"teardown", localattempts.Unknown, revID(2), ""},
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d records: %+v", len(got), got)
	}
	for i, w := range wants {
		a := got[i]
		effects := ""
		if a.Operation != nil {
			effects = a.Operation.Effects
		}
		if a.Input.Action != w.action || a.State != w.state || a.Input.SourceRevision != w.rev || effects != w.effects {
			t.Errorf("%d: got %s %s %q %q, want %+v", i, a.Input.Action, a.State, a.Input.SourceRevision, effects, w)
		}
	}
	if !got[0].StartedAt.Equal(old.CreatedAt) || !got[1].StartedAt.Equal(*recs[6].SentAt) {
		t.Error("a record starts when it was sent, or when it was made if that was not kept")
	}
}

func hostDeployedHandler(t *testing.T, src *fakeSource, recs ...*hostdeploy.Record) (*Handler, string) {
	t.Helper()
	h := deployedHandler(src)
	dir := t.TempDir()
	st := hostdeploy.NewStore(dir)
	for _, rec := range recs {
		if err := st.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	h.EnableHostDeploys(hostdeploy.New(nil, st, nil))
	return h, dir
}

func TestDeployedRevisionReadsTheDeployRecords(t *testing.T) {
	local := &store.Stack{Name: "demo", CreatedAt: time.Now().Add(-24 * time.Hour)}
	ok := func(n int, ago time.Duration) *hostdeploy.Record {
		return attempt("up", "succeeded", revID(n), ago)
	}
	up := func(outcome string, n int, ago time.Duration) *hostdeploy.Record {
		rev := ""
		if n > 0 {
			rev = revID(n)
		}
		return hostRecord(hostdeploy.LocalHost, "up", outcome, "workspace", rev, ago, "")
	}
	for _, tc := range []struct {
		name         string
		recs         []*hostdeploy.Record
		state, label string
		id           string
	}{
		{"a newer deploy after an older one", []*hostdeploy.Record{ok(2, 2*time.Hour), up("succeeded", 3, time.Hour)}, "deployed", "deployed r3", revID(3)},
		{"an unknown deploy hides the earlier success", []*hostdeploy.Record{ok(3, 2*time.Hour), up("unknown", 3, time.Hour)}, "unknown", "deployed revision unknown", ""},
		{"a down through the agent", []*hostdeploy.Record{ok(3, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "down", "succeeded", "workspace", "", time.Hour, "")}, "removed", "not deployed (removed)", ""},
		{"a teardown through the agent", []*hostdeploy.Record{ok(3, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "teardown", "succeeded", "workspace", "", time.Hour, "")}, "removed", "not deployed (removed)", ""},
		{"an unknown teardown through the agent", []*hostdeploy.Record{ok(3, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "teardown", "unknown", "workspace", "", time.Hour, "")}, "unknown", "deployed revision unknown", ""},
		{"a pending teardown through the agent", []*hostdeploy.Record{ok(3, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "teardown", "", "workspace", "", time.Hour, "")}, "unknown", "deployed revision unknown", ""},
		{"an agent deploy that kept no revision", []*hostdeploy.Record{ok(3, 2*time.Hour), up("succeeded", 0, time.Hour)}, "unknown", "deployed revision unknown", ""},
		{"a failed agent deploy that changed nothing", []*hostdeploy.Record{ok(2, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "up", "failed", "workspace", revID(3), time.Hour, `{"outcome":"failed","resources":[{"state":"not_attempted"}]}`)}, "deployed", "deployed r2", revID(2)},
		{"a failed agent deploy whose resource failed", []*hostdeploy.Record{ok(2, 2*time.Hour), hostRecord(hostdeploy.LocalHost, "up", "failed", "workspace", revID(3), time.Hour, `{"outcome":"failed","resources":[{"verb":"recreate","state":"failed"}]}`)}, "unknown", "deployed revision unknown", ""},
		{"agent records alone", []*hostdeploy.Record{up("succeeded", 3, time.Hour)}, "deployed", "deployed r3", revID(3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := hostDeployedHandler(t, newFakeSource(3, false), tc.recs...)
			h.EnableLocalDeploys()
			got := h.deployedRevision(context.Background(), local)
			if !got.Show || got.State != tc.state || got.Label != tc.label || got.ID != tc.id {
				t.Fatalf("got %+v", got)
			}
			if got.State == "unknown" && got.Note == "" {
				t.Fatal("unknown must show its reason")
			}
		})
	}

	t.Run("nothing is said while local deploys are off", func(t *testing.T) {
		h, _ := hostDeployedHandler(t, newFakeSource(3, false), ok(2, 2*time.Hour), up("succeeded", 3, time.Hour))
		if got := h.deployedRevision(context.Background(), local); got.Show {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("records of an earlier stack of the same name", func(t *testing.T) {
		h, _ := hostDeployedHandler(t, newFakeSource(3, false), up("unknown", 3, time.Hour))
		h.EnableLocalDeploys()
		recreated := &store.Stack{Name: "demo", CreatedAt: time.Now()}
		if got := h.deployedRevision(context.Background(), recreated); got.State != "never" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("unreadable deploy records", func(t *testing.T) {
		h, dir := hostDeployedHandler(t, newFakeSource(3, false), ok(2, 2*time.Hour), up("succeeded", 3, time.Hour))
		h.EnableLocalDeploys()
		if err := os.WriteFile(filepath.Join(dir, "demo", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := h.deployedRevision(context.Background(), local)
		if got.State != "unavailable" || !got.Show || got.Note == "" {
			t.Fatalf("got %+v", got)
		}
	})
}

// A workspace stack on a paired host has a deployed revision from that host's
// records alone: Brine's own agent is not about it, and nor is another host.
func TestDeployedRevisionOfAPairedStack(t *testing.T) {
	paired := &store.Stack{Name: "demo", CreatedAt: time.Now().Add(-24 * time.Hour), Host: "h1"}
	h, _ := hostDeployedHandler(t, newFakeSource(3, false),
		attempt("up", "succeeded", revID(1), time.Minute),
		hostRecord("h1", "up", "succeeded", "workspace", revID(2), time.Hour, ""),
		hostRecord("h2", "up", "unknown", "workspace", revID(3), time.Minute, ""))
	if got := h.deployedRevision(context.Background(), paired); got.Show {
		t.Fatalf("without paired hosts: %+v", got)
	}
	h.hosts = &hostsAccess{}
	if got := h.deployedRevision(context.Background(), paired); got.State != "deployed" || got.Label != "deployed r2" || got.Ahead != "r3 not deployed" {
		t.Fatalf("got %+v", got)
	}
}
