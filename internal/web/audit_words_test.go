package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/testutil"
)

func TestEveryRecordedActionHasWords(t *testing.T) {
	actions := audit.Actions()
	for _, step := range []moves.Step{moves.Survey, moves.Check, moves.Down, moves.Mark, moves.Copy, moves.Switch, moves.Finish,
		moves.BackDown, moves.BackMark, moves.BackSwitch, moves.BackOpen, moves.BackUndo, moves.Unlock, moves.CleanUp} {
		actions = append(actions, "stack.move."+string(step))
	}
	for _, action := range actions {
		if auditActions[action] == "" {
			t.Errorf("the audit log has no words for %s", action)
		}
	}
}

func TestAuditRowsInWords(t *testing.T) {
	row := func(action, result string, options ...string) auditRow {
		return auditRow{Entry: audit.Entry{Action: action, Result: result, Stack: "media", Options: options}}
	}
	rows := []auditRow{
		row("stack.host_plan", audit.ResultAccepted),
		row("stack.restart", audit.ResultError),
		row("stack.deploy", audit.ResultAccepted, "stop"),
		row("stack.teardown", audit.ResultStarted, "delete data"),
		row("stack.of_tomorrow", audit.ResultAccepted),
	}
	(&activityPages{&Handler{}}).inWords(t.Context(), rows)
	for i, want := range []struct {
		words string
		marks int
	}{{"Plan", 0}, {"Restart", 0}, {"Stop", 0}, {"Tear down", 1}, {"stack.of_tomorrow", 0}} {
		if got := rows[i]; got.Words != want.words || len(got.Marks) != want.marks || got.Subject != "media" {
			t.Errorf("%s: %+v, want %q and %d marks", got.Action, got.auditWords, want.words, want.marks)
		}
	}
}

// A group is named by what it is called now, and by its ID once it is gone.
func TestAuditRowsNameTheGroup(t *testing.T) {
	h := newHandler(t, Deps{})
	h.Groups = groups.Open(filepath.Join(t.TempDir(), "groups.json"), groups.Stacks(h.Stacks, h))
	g, err := h.Groups.Save(groups.Group{Name: "Media"})
	testutil.OK(t, err)
	rows := []auditRow{
		{Entry: audit.Entry{Action: "group.update", Object: g.ID, Result: audit.ResultAccepted}},
		{Entry: audit.Entry{Action: "group.delete", Object: "grp_gone", Result: audit.ResultAccepted}},
	}
	(&activityPages{h}).inWords(t.Context(), rows)
	if rows[0].Words != "Change group" || rows[0].Subject != "Media" || rows[1].Subject != "grp_gone" {
		t.Errorf("%+v %+v", rows[0].auditWords, rows[1].auditWords)
	}
}

// A host is named by what it is called now, and by its ID once it is gone.
func TestAuditRowsNameTheHost(t *testing.T) {
	h := newHandler(t, Deps{})
	h.fleet = h.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "media"}}, &fakePairing{})
	entry := func(action, host, object string) auditRow {
		return auditRow{Entry: audit.Entry{Action: action, Host: host, Object: object, Result: audit.ResultAccepted}}
	}
	rows := []auditRow{entry("host.rename", "h1", "h1"), entry("host.revoke", "h_gone", "h_gone"),
		entry("stack.start", "h1", "web"), entry("stack.start", "h_gone", "web")}
	(&activityPages{h}).inWords(t.Context(), rows)
	if rows[0].Words != "Rename host" || rows[0].Subject != "media" || !rows[0].NoHost || rows[1].Subject != "h_gone" {
		t.Errorf("%+v %+v", rows[0].auditWords, rows[1].auditWords)
	}
	if rows[0].Host != "media" || rows[2].Host != "media" || rows[2].NoHost || rows[3].Host != "h_gone" {
		t.Errorf("hosts %q %q %q", rows[0].Host, rows[2].Host, rows[3].Host)
	}
}

// A reviewed plan is applied at one address, so the log is told what it is.
func TestApplyingAStopSaysSoInTheAuditLog(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	id := requestID(t, r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"stop"}}).Body.String())
	store := audit.Open(t.TempDir(), 0)
	req := httptest.NewRequest(http.MethodPost, r.onHost("/web/stacks/local/web/host/apply"), strings.NewReader(url.Values{"request": {id}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range r.session {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	audit.Middleware(store, r.router.(chi.Routes))(r.router).ServeHTTP(w, req)
	page, err := store.Read("", 0, 10)
	testutil.OK(t, err)
	if w.Code != http.StatusOK || len(page.Entries) == 0 {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	rows := []auditRow{{Entry: page.Entries[0]}}
	(&activityPages{r.handler}).inWords(t.Context(), rows)
	if rows[0].Action != "stack.deploy" || rows[0].Words != "Stop" || len(rows[0].Marks) != 0 {
		t.Errorf("%+v", rows[0])
	}
}
