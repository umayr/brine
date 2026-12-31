package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// Not parallel: it reads what is logged.
func TestPlanShowsTheChangedLines(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })

	r := newDeployRig(t)
	h := r.handler
	h.Versions = history.Open(t.Context(), t.TempDir(), h.Stacks, h.Git)
	if err := h.Versions.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	r.remake(t)
	write := func(files map[string]string) {
		t.Helper()
		saved := h.Versions.Saving(t.Context(), "web", "admin", history.Browser)
		for name, text := range files {
			testutil.OK(t, h.Stacks.WriteFileBytes("web", name, []byte(text)))
		}
		saved()
	}
	numbered := func(word string, n int) string {
		var out strings.Builder
		for i := range n {
			fmt.Fprintf(&out, "%s %d\n", word, i)
		}
		return out.String()
	}
	write(map[string]string{
		"prometheus.yml": "scrape: 60s\nkept: yes\n", "gone.yml": "gonemarker\n", "app.env": "TOKEN=oldsecretmarker\n",
		"blob.bin": "a\x00b", "big.txt": numbered("oldbig", 2100), "long.txt": numbered("oldlong", 30), "same.txt": "same\n",
		"here.txt": "here\n",
	})
	files := []string{"prometheus.yml", "gone.yml", "app.env", "blob.bin", "big.txt", "long.txt", "same.txt", "here.txt"}
	r.host.Answer = func(*agentapi.DeployRequest) (out []*agentapi.PlannedChange) {
		for _, name := range files {
			out = append(out, change("create", "file", name))
		}
		return out
	}
	testutil.OK(t, h.Stacks.SetHost("web", "h1"))
	if out, err := h.Deploys.Run(t.Context(), "web", "admin", hostdeploy.ActionUp, "web", nil); err != nil || !out.Record.Succeeded() {
		t.Fatal(out.Record, err)
	}

	write(map[string]string{
		"prometheus.yml": "scrape: 15s\nkept: yes\n", "app.env": "TOKEN=newsecretmarker\n", "blob.bin": "a\x00c",
		"big.txt": numbered("newbig", 2100), "long.txt": numbered("newlong", 30), "new.yml": "freshmarker\nmore\n",
	})
	testutil.OK(t, h.Stacks.DeleteFile("web", "gone.yml"))
	restart := change("restart", "container", "web-app")
	restart.Fields = []*agentapi.PlannedField{{Name: "reason", After: "bound file changed"}}
	restart.Detail = "prometheus.yml, long.txt"
	r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
		return []*agentapi.PlannedChange{
			change("update", "file", "prometheus.yml"), change("create", "file", "new.yml"), change("remove", "file", "gone.yml"),
			change("update", "file", "app.env"), change("update", "file", "blob.bin"), change("update", "file", "big.txt"),
			change("update", "file", "long.txt"), change("update", "file", "same.txt"), change("create", "file", "here.txt"), restart,
		}
	}
	w := r.post("/web/stacks/local/web/host/plan", nil)
	body := w.Body.String()
	// of is the row of one change.
	of := func(body, name string) string {
		t.Helper()
		_, row, ok := strings.Cut(body, `ui-diff-name">file `+name+"<")
		if !ok {
			t.Fatalf("no row for %s: %s", name, body)
		}
		row, _, _ = strings.Cut(row, `<div class="ui-diff-svc"`)
		return row
	}
	has := func(name string, want ...string) {
		t.Helper()
		row := of(body, name)
		for _, text := range want {
			if !strings.Contains(row, text) {
				t.Errorf("%s: no %q in %s", name, text, row)
			}
		}
	}
	has("prometheus.yml", "1 added, 1 removed", "scrape: 60s", "scrape: 15s", "kept: yes")
	has("new.yml", "2 added<", "freshmarker", ">Show<", " hidden>")
	has("gone.yml", "1 removed<", "gonemarker")
	has("app.env", "1 added, 1 removed", "Not shown: it may hold a secret")
	has("blob.bin", "Not text")
	has("big.txt", "Too large to compare")
	has("long.txt", "30 added, 30 removed", ">Show<", " hidden>")
	has("same.txt", "The host&#39;s file differs")
	has("here.txt", "Missing on the host")
	if strings.Contains(of(body, "prometheus.yml"), " hidden>") || strings.Contains(of(body, "same.txt"), "data-line-count") {
		t.Error("a short change is folded, or the host's difference is counted")
	}
	if strings.Contains(body, "secretmarker") {
		t.Error("lines of a file that may hold a secret are shown")
	}
	if !strings.Contains(body, "data-host-change-note>prometheus.yml, long.txt<") || strings.Contains(body, "bound file changed") {
		t.Error("the restart does not name its files:", body)
	}

	// Who may not read the stack's files is given the count alone.
	records, err := h.Deploys.Records("web")
	testutil.OK(t, err)
	var plan *hostdeploy.Record
	for _, rec := range records {
		if rec.State == hostdeploy.StateReviewed {
			plan = rec
		}
	}
	session, err := h.Auth.StartSession("sso:viewer", auth.RoleViewer)
	testutil.OK(t, err)
	request := httptest.NewRequest(http.MethodGet, hiddenPath, nil)
	request.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	router := chi.NewRouter()
	router.Use(h.Auth.Middleware)
	h.Auth.SetRoutes(router)
	var viewed *hostReviewData
	router.Get(hiddenPath, func(_ http.ResponseWriter, r *http.Request) { viewed, err = reviewView(r.Context(), h, plan) })
	router.ServeHTTP(httptest.NewRecorder(), request)
	testutil.OK(t, err)
	if viewed == nil {
		t.Fatal("no review for a viewer")
	}
	counted := 0
	for _, c := range viewed.Changes {
		if f := c.File; f != nil {
			counted += f.Added + f.Removed
			if f.Lines != nil || f.Why != "" {
				t.Error("a viewer is shown", c.Name, f.Why)
			}
		}
	}
	if counted == 0 {
		t.Error("a viewer has no counts")
	}

	// No content goes into a record or a log.
	raw, err := json.Marshal(records)
	testutil.OK(t, err)
	for _, marker := range []string{"secretmarker", "freshmarker", "gonemarker", "scrape: ", "newlong"} {
		if bytes.Contains(raw, []byte(marker)) || strings.Contains(logged.String(), marker) {
			t.Error("content is kept or logged:", marker)
		}
	}

	// The Compose tab counts the files that differ from what is deployed.
	page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	if !strings.Contains(page, `/line-counts" hx-trigger="intersect once"`) || strings.Contains(page, "data-line-count") {
		t.Error("the page does not ask for the counts once the tab is shown")
	}
	const at = "/web/stacks/local/web/line-counts"
	counts := r.do("GET", at, r.session, nil).Body.String()
	// tab is the count of one file, whose place is on its tab.
	tab := func(name string) string {
		_, button, _ := strings.Cut(page, `data-file="`+name+`" aria-pressed`)
		button, _, _ = strings.Cut(button, "</button>")
		slot := lineSlot(name)
		if !strings.Contains(button, `id="`+slot+`"`) {
			t.Error("no place for the count of", name)
		}
		_, count, _ := strings.Cut(counts, `id="`+slot+`" hx-swap-oob="true">`)
		count, _, _ = strings.Cut(count, `<span id="lines-`)
		return count
	}
	// Once asked for, they are asked for again when the stack changes.
	if !strings.Contains(counts, `hx-trigger="brine:stack-changed from:body"`) || !strings.Contains(counts, `/line-counts" hx-trigger`) {
		t.Error("not asked for again:", counts)
	}
	// Denied without a session, and to who is given no files.
	if w := r.do("GET", at, nil, nil); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "data-line-count") {
		t.Error("counts without a session:", w.Code)
	}
	if w := r.do("GET", at, map[string]string{"Cookie": auth.SessionCookie + "=" + session}, nil); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "data-line-count") {
		t.Error("counts for a viewer:", w.Code, w.Body.String())
	}
	if !strings.Contains(tab("prometheus.yml"), "1 added, 1 removed") || !strings.Contains(tab("new.yml"), "2 added") ||
		strings.Contains(tab("same.txt"), "data-line-count") || strings.Contains(tab("blob.bin"), "data-line-count") {
		t.Error("tabs:", tab("prometheus.yml"), tab("new.yml"), tab("same.txt"), tab("blob.bin"))
	}
	// A file as deployed has its place emptied, so that no earlier count stays.
	if !strings.Contains(counts, `id="`+lineSlot("compose.pkl")+`" hx-swap-oob="true"></span>`) {
		t.Error("the place of an unchanged file is not filled:", counts)
	}

	// After a deploy that left the host unknown, the plan is as it was before.
	r.host.Outcome = hostdeploy.OutcomeUnknown
	_, err = h.Deploys.Run(t.Context(), "web", "admin", hostdeploy.ActionUp, "web", nil)
	testutil.OK(t, err)
	viewed, err = reviewView(t.Context(), h, plan)
	testutil.OK(t, err)
	for _, c := range viewed.Changes {
		if c.File != nil {
			t.Error("counted after an unknown outcome:", c.Name)
		}
	}
}
