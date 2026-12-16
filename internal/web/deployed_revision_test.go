package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
)

type fakeLedger struct {
	records []localattempts.Record
	err     error
}

func (l fakeLedger) List(string, time.Time) ([]localattempts.Record, error) { return l.records, l.err }

// fakeSource serves one stack's lineage. files is the current workspace;
// headFiles is what the newest retained revision holds.
type fakeSource struct {
	ids       []string
	files     map[string][]byte
	headFiles map[string][]byte
	err       error
}

func revID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

func newFakeSource(n int, edited bool) *fakeSource {
	f := &fakeSource{files: map[string][]byte{"compose.pkl": []byte("a")}, headFiles: map[string][]byte{"compose.pkl": []byte("a")}}
	if edited {
		f.files = map[string][]byte{"compose.pkl": []byte("b")}
	}
	for i := 1; i <= n; i++ {
		f.ids = append(f.ids, revID(i))
	}
	return f
}
func (f *fakeSource) ReviewSource(context.Context, string) (store.SourceView, error) {
	if f.err != nil {
		return store.SourceView{}, f.err
	}
	return store.SourceView{Scope: "scope", Entrypoint: "compose.pkl", Revisions: f.ids, Files: f.files}, nil
}
func (*fakeSource) CommitSource(context.Context, string, string, store.SourceChange) error {
	return store.ErrSourceUnavailable
}
func (*fakeSource) CommitAutomaticCheckpoint(context.Context, string, string, store.SourceChange) error {
	return store.ErrSourceUnavailable
}
func (*fakeSource) SourceCheckpointDefault() (bool, error)                 { return false, nil }
func (*fakeSource) SetSourceCheckpointDefault(context.Context, bool) error { return nil }
func (f *fakeSource) PutChain(context.Context, string, []string, []snapshothistory.SourceRevision) ([]string, error) {
	return nil, store.ErrSourceUnavailable
}
func (f *fakeSource) Get(_ string, id string) (snapshothistory.SourceRevision, error) {
	for i, have := range f.ids {
		if have == id {
			parent := ""
			if i > 0 {
				parent = f.ids[i-1]
			}
			return snapshothistory.SourceRevision{Parent: parent, Actor: "operator", Entrypoint: "compose.pkl", Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Files: f.headFiles}, nil
		}
	}
	return snapshothistory.SourceRevision{}, store.ErrSourceUnavailable
}
func (*fakeSource) Usage(context.Context) (snapshothistory.SourceArchiveUsage, error) {
	return snapshothistory.SourceArchiveUsage{}, errors.New("unavailable")
}

func attempt(action string, state localattempts.State, rev string, ago time.Duration) localattempts.Record {
	started := time.Now().UTC().Add(-ago)
	r := localattempts.Record{ID: strings.Repeat("0", 32), Input: localattempts.Input{Action: action, SourceRevision: rev}, State: state, StartedAt: started}
	if state != localattempts.Pending {
		r.FinishedAt = started.Add(time.Second)
	}
	return r
}

func deployedHandler(src *fakeSource, ledger localattempts.Reader) *Handler {
	h := &Handler{localAttempts: ledger}
	h.EnableSyntheticSourceHistory(src, src)
	return h
}

func TestDeployedRevisionStates(t *testing.T) {
	stack := &store.Stack{Name: "demo", CreatedAt: time.Now()}
	ok := func(n int, ago time.Duration) localattempts.Record {
		return attempt("deploy", localattempts.ReturnedOK, revID(n), ago)
	}
	for _, tc := range []struct {
		name         string
		src          *fakeSource
		ledger       fakeLedger
		state, label string
		ahead        string
		id           string
	}{
		{"current", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{ok(3, time.Hour)}}, "deployed", "deployed r3", "", revID(3)},
		{"source ahead", newFakeSource(4, false), fakeLedger{records: []localattempts.Record{ok(2, time.Hour)}}, "deployed", "deployed r2", "r4 not deployed", revID(2)},
		{"unretained edits", newFakeSource(3, true), fakeLedger{records: []localattempts.Record{ok(3, time.Hour)}}, "deployed", "deployed r3", "unretained edits not deployed", revID(3)},
		{"failure keeps previous", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.ReturnedError, revID(3), time.Minute), ok(2, time.Hour)}}, "deployed", "deployed r2", "r3 not deployed", revID(2)},
		{"unknown does not advance", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.Unknown, revID(3), time.Minute), ok(2, time.Hour)}}, "unknown", "deployed revision unknown", "", ""},
		{"lost reply (stale pending)", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.Pending, revID(3), 48*time.Hour), ok(2, 72*time.Hour)}}, "unknown", "deployed revision unknown", "", ""},
		{"never", newFakeSource(3, false), fakeLedger{}, "never", "never deployed", "", ""},
		{"removed", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("teardown", localattempts.ReturnedOK, "", time.Minute), ok(2, time.Hour)}}, "removed", "not deployed (removed)", "", ""},
		{"deployed revision left the lineage", newFakeSource(1, false), fakeLedger{records: []localattempts.Record{ok(5, time.Hour)}}, "unknown", "deployed revision unknown", "", ""},
		{"deploy in progress hides the old revision as current", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.Pending, revID(3), time.Minute), ok(2, time.Hour)}}, "progress", "deploy in progress", "", ""},
		{"failed newest deploy is qualified", newFakeSource(2, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.ReturnedError, revID(2), time.Minute), ok(2, time.Hour)}}, "deployed", "deployed r2", "", revID(2)},
		{"ledger unreadable", newFakeSource(3, false), fakeLedger{err: errors.New("unreadable")}, "unavailable", "deployed revision unavailable", "", ""},
		{"deploy of unretained source", newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.ReturnedOK, "", time.Hour)}}, "unknown", "deployed revision unknown", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := deployedHandler(tc.src, tc.ledger).deployedRevision(context.Background(), stack)
			if !got.Show || got.State != tc.state || got.Label != tc.label || got.Ahead != tc.ahead || got.ID != tc.id {
				t.Fatalf("got %+v", got)
			}
			if (got.State == "unknown" || got.State == "unavailable") && got.Note == "" {
				t.Fatal("unknown and unavailable must show their reason as visible text")
			}
		})
	}
}

func TestDeployedRevisionProgressAndFailureDetails(t *testing.T) {
	stack := &store.Stack{Name: "demo", CreatedAt: time.Now()}
	h := deployedHandler(newFakeSource(3, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.Pending, revID(3), time.Minute), attempt("deploy", localattempts.ReturnedOK, revID(2), time.Hour)}})
	got := h.deployedRevision(context.Background(), stack)
	if got.Note != "last deployed r2" || got.Number != 0 || got.Qualifier != "" {
		t.Fatalf("progress: %+v", got)
	}
	h = deployedHandler(newFakeSource(2, false), fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.ReturnedError, revID(2), time.Minute), attempt("deploy", localattempts.ReturnedOK, revID(1), time.Hour)}})
	if got = h.deployedRevision(context.Background(), stack); got.Qualifier != "last deploy failed" || got.Label != "deployed r1" || got.Ahead != "r2 not deployed" {
		t.Fatalf("failed: %+v", got)
	}
}

func TestDeployedRevisionHiddenWhenNothingCanBeSaid(t *testing.T) {
	stack := &store.Stack{Name: "demo"}
	src := newFakeSource(2, false)
	ledger := fakeLedger{records: []localattempts.Record{attempt("deploy", localattempts.ReturnedOK, revID(2), time.Hour)}}
	noHistory := &Handler{localAttempts: ledger}
	noLedger := &Handler{}
	noLedger.EnableSyntheticSourceHistory(src, src)
	remote := deployedHandler(src, ledger)
	remote.remoteEnabled = true
	for name, h := range map[string]*Handler{"no source history": noHistory, "no ledger": noLedger, "remote": remote} {
		if got := h.deployedRevision(context.Background(), stack); got.Show {
			t.Errorf("%s: %+v", name, got)
		}
	}
	git := deployedHandler(src, ledger)
	if got := git.deployedRevision(context.Background(), &store.Stack{Name: "g", Git: &store.GitSource{}}); got.Show {
		t.Errorf("git: %+v", got)
	}
}

func TestRetainedRevisionOf(t *testing.T) {
	stack := &store.Stack{Name: "demo"}
	if got := deployedHandler(newFakeSource(3, false), fakeLedger{}).RetainedRevisionOf(context.Background(), stack); got != revID(3) {
		t.Fatalf("matching files: %q", got)
	}
	if got := deployedHandler(newFakeSource(3, true), fakeLedger{}).RetainedRevisionOf(context.Background(), stack); got != "" {
		t.Fatalf("unretained edits must not name a revision: %q", got)
	}
	if got := deployedHandler(newFakeSource(0, false), fakeLedger{}).RetainedRevisionOf(context.Background(), stack); got != "" {
		t.Fatalf("no revisions: %q", got)
	}
	unreadable := newFakeSource(3, false)
	unreadable.err = store.ErrSourceUnavailable
	if got := deployedHandler(unreadable, fakeLedger{}).RetainedRevisionOf(context.Background(), stack); got != "" {
		t.Fatalf("unreadable source: %q", got)
	}
	if got := (&Handler{}).RetainedRevisionOf(context.Background(), stack); got != "" {
		t.Fatalf("no history: %q", got)
	}
	if got := deployedHandler(newFakeSource(3, false), fakeLedger{}).RetainedRevisionOf(context.Background(), &store.Stack{Name: "g", Git: &store.GitSource{}}); got != "" {
		t.Fatalf("git: %q", got)
	}
}

func renderDetail(t *testing.T, data *stackDetailData) string {
	t.Helper()
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := templates.pages["stacks/detail.html"].Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestStatusLineDeployedMarkers(t *testing.T) {
	stack := &store.Stack{Name: "demo"}
	html := renderDetail(t, &stackDetailData{Stack: stack, Deployed: deployedRevision{Show: true, State: "deployed", Number: 2, Label: "deployed r2", Ahead: "r4 not deployed", Qualifier: "last deploy failed", At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}})
	for _, want := range []string{`id="stack-deployed"`, "deployed r2", `<time data-relative`, `class="exact-time"`, "2026-01-02 03:04:05 UTC", "last deploy failed", `href="#plan-result"`, "r4 not deployed"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q", want)
		}
	}
	html = renderDetail(t, &stackDetailData{Stack: stack, Deployed: deployedRevision{Show: true, State: "unknown", Label: "deployed revision unknown", Note: "why it is unknown"}})
	if !strings.Contains(html, "deployed revision unknown") || !strings.Contains(html, `>why it is unknown</span>`) || strings.Contains(html, `href="#plan-result"`) {
		t.Error("unknown state")
	}
	if html = renderDetail(t, &stackDetailData{Stack: stack}); strings.Contains(html, "stack-deployed") {
		t.Error("nothing to say must render nothing")
	}
	// With Plan disabled the ahead text is not a dead link.
	html = renderDetail(t, &stackDetailData{Stack: stack, EngineAlignment: engineAlignment{Blocked: true}, Deployed: deployedRevision{Show: true, State: "deployed", Label: "deployed r1", Ahead: "r2 not deployed"}})
	if strings.Contains(html, `href="#plan-result"`) || !strings.Contains(html, "r2 not deployed") {
		t.Error("ahead text must not link to a disabled Plan")
	}
}

func TestHistoryRowMarksDeployedRevision(t *testing.T) {
	h := &Handler{}
	w := newRecorder()
	h.renderPartial(w, newRequest(), "stack-history", historyPage{Stack: "demo", Enabled: true, Page: 1, Rows: []revisionRow{{Number: 3, Count: 1, ID: revID(3)}, {Number: 2, Count: 1, ID: revID(2), Deployed: true}}})
	body := w.Body.String()
	if strings.Count(body, "ui-history-deployed") != 1 {
		t.Fatalf("exactly one row is marked deployed:\n%s", body)
	}
	if i, j := strings.Index(body, "r2"), strings.Index(body, "ui-history-deployed"); i < 0 || j < i {
		t.Fatal("the mark belongs to the r2 row")
	}
}

func TestRestartCountPlumbing(t *testing.T) {
	zero, three := uint64(0), uint64(3)
	if restartCount(nil) != "" || restartCount(&zero) != "0" || restartCount(&three) != "3" {
		t.Fatal("unknown must stay empty and a reported zero must stay 0")
	}
	view := newContainerView(engine.ContainerInfo{ID: "a", Name: "a", State: "running", RestartCount: &zero}, "s")
	if view.Restarts != "0" {
		t.Fatalf("zero lost: %q", view.Restarts)
	}
	if newContainerView(engine.ContainerInfo{ID: "b", Name: "b", State: "running"}, "s").Restarts != "" {
		t.Fatal("unknown became a number")
	}
	h := &Handler{}
	w := newRecorder()
	h.renderPartial(w, newRequest(), "container-rows", []engine.ContainerInfo{
		{ID: "a1", Name: "known-zero", State: "running", RestartCount: &zero},
		{ID: "b2", Name: "known-three", State: "running", RestartCount: &three},
		{ID: "c3", Name: "unknown", State: "running"},
	})
	body := w.Body.String()
	for _, want := range []string{`data-col="restarts" class="ui-cell-muted" data-l="Restarts">0<`, `data-l="Restarts">3<`, "Restart count not reported"} {
		if !strings.Contains(body, want) {
			t.Errorf("container rows missing %q", want)
		}
	}
	if strings.Count(body, "Restart count not reported") != 1 {
		t.Error("only the unknown container shows the not-reported dash")
	}
}

func TestAttentionReasonCarriesRestartCount(t *testing.T) {
	five, zero, one := uint64(5), uint64(0), uint64(1)
	loop := engine.ContainerInfo{ID: "a", Name: "api", State: "restarting", Status: "Restarting (1) 5 seconds ago", Stack: "s"}
	for _, tc := range []struct {
		count *uint64
		want  string
	}{
		{nil, "Restarting (1) 5 seconds ago"},
		{&zero, "Restarting (1) 5 seconds ago"},
		{&one, "Restarting (1) 5 seconds ago · restarted 1 time"},
		{&five, "Restarting (1) 5 seconds ago · restarted 5 times"},
	} {
		c := loop
		c.RestartCount = tc.count
		p, ok := problemOf(c)
		if !ok || p.Status != tc.want {
			t.Errorf("count %v: %q (%v), want %q", tc.count, p.Status, ok, tc.want)
		}
	}
	// A running container that restarted in the past is not a new problem.
	if _, ok := problemOf(engine.ContainerInfo{ID: "b", Name: "web", State: "running", Status: "Up 3 hours", RestartCount: &five}); ok {
		t.Error("a past restart count alone must not raise attention")
	}
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }
func newRequest() *http.Request               { return httptest.NewRequest(http.MethodGet, "/", nil) }
