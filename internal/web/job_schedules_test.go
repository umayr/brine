package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/webhooks"
)

func TestJobSchedulesPageAndAPI(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	sendJSON := func(path string, headers map[string]string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.router.ServeHTTP(w, req)
		return w
	}
	const tab, api = "/web/stacks/local/web/schedules", "/api/stacks/local/web/schedules"
	page := func(method, path string, form url.Values, code int) string {
		t.Helper()
		w := r.do(method, path, r.session, form)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	get := func() string { t.Helper(); return page("GET", tab, nil, 200) }
	hasAll(t, "schedules", get(), "data-schedules-off")

	d := &backupFixtureDispatcher{}
	r.handler.Webhooks, r.handler.Triggers = svc, d
	recipe := backupRecipe(t, r)
	recipe.Jobs(t, "backup", "sync", "prune")
	body := get()
	hasAll(t, "schedules", body, "data-schedules-none", "data-schedule-add")
	lacks(t, body, "data-schedule-form", "data-schedules-off")
	form := func(job, when string) url.Values {
		return url.Values{"job": {job}, "when": {when}, "at": {"00:50"}, "zone": {"Europe/London"}}
	}
	// The stack's backup cannot be scheduled here too, and is not offered.
	page("POST", "/web/stacks/local/web/backups", url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"UTC"}, "max_age_hours": {"36"}}, 200)
	body = page("GET", tab+"?add=1", nil, 200)
	hasAll(t, "form", body, "data-schedule-form", `<option value="sync">sync</option>`, `<option value="180">Every 3 hours</option>`)
	lacks(t, body, `<option value="backup">`)

	// Only the owner's browser session changes anything; the owner's token may
	// run one and read them, as with the backup.
	for _, path := range []string{tab, tab + "/run", tab + "/enable", tab + "/remove"} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer()} {
			if w := r.do("POST", path, headers, form("sync", "180")); w.Code < 400 {
				t.Fatalf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	for method, path := range map[string]string{"GET": api, "POST": api + "/run"} {
		if w := r.do(method, path, nil, nil); w.Code < 300 {
			t.Fatalf("signed out %s %s: %d", method, path, w.Code)
		}
	}
	schedules := func() []webhooks.Trigger {
		t.Helper()
		stack, err := r.handler.Stacks.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		all, err := svc.JobSchedules(context.Background(), webhooks.StackID("web", stack.CreatedAt))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	if rows := schedules(); len(rows) != 0 {
		t.Fatal("a refused request saved", rows)
	}

	for why, bad := range map[string]url.Values{
		"no job":   form("", "180"),
		"gone":     form("dump", "180"),
		"interval": form("sync", "45"),
		"time":     {"job": {"sync"}, "when": {""}, "at": {"3am"}, "zone": {"UTC"}},
	} {
		body = page("POST", tab, bad, http.StatusBadRequest)
		hasAll(t, why, body, "Nothing was saved.")
	}
	hasAll(t, "backup", page("POST", tab, form("backup", ""), http.StatusConflict), "scheduled already")
	d.refuse = true
	page("POST", tab, form("sync", "180"), http.StatusForbidden)
	d.refuse = false
	if rows := schedules(); len(rows) != 0 {
		t.Fatal("saved", rows)
	}

	hasAll(t, "saved", page("POST", tab, form("sync", "180"), 200), "Schedule saved.", `data-job-schedule="sync"`, "Every 3 hours from 00:50", "No run yet")
	hasAll(t, "twice", page("POST", tab, form("sync", "60"), http.StatusConflict), "scheduled already")
	edit := form("sync", "mon")
	edit.Set("edit", "1")
	hasAll(t, "edited", page("POST", tab, edit, 200), "Mondays at 00:50")
	hasAll(t, "edit form", page("GET", tab+"?edit=sync", nil, 200), `<option value="mon" selected>`, `name="edit" value="1"`)
	hasAll(t, "second", page("POST", tab, form("prune", ""), 200), "Daily at 00:50", `data-job-schedule="prune"`)

	only := url.Values{"job": {"sync"}}
	hasAll(t, "off", page("POST", tab+"/enable", url.Values{"job": {"sync"}, "on": {"0"}}, 200), "Schedule turned off.", "Turn on")
	hasAll(t, "run off", page("POST", tab+"/run", only, http.StatusConflict), "Nothing was started.")
	page("POST", tab+"/enable", url.Values{"job": {"sync"}, "on": {"1"}}, 200)
	hasAll(t, "run", page("POST", tab+"/run", only, 200), "Run queued.", "Queued")
	hasAll(t, "run again", page("POST", tab+"/run", only, http.StatusConflict), "queued or running")
	if w := r.do("POST", api+"/run", hostsBearer(), nil); w.Code < 400 {
		t.Fatalf("no job named: %d %s", w.Code, w.Body)
	}
	read := r.do("GET", api, hostsBearer(), nil).Body.String()
	for _, want := range []string{`"job":"sync"`, `"job":"prune"`, `"status":"accepted"`, `"day":"mon"`, `"enabled":true`} {
		if !strings.Contains(read, want) {
			t.Fatalf("API lacks %s: %s", want, read)
		}
	}
	for job, code := range map[string]int{"prune": http.StatusAccepted, "backup": http.StatusNotFound} {
		if w := sendJSON(api+"/run", hostsBearer(), `{"job":"`+job+`"}`); w.Code != code {
			t.Fatalf("API run of %s: %d %s", job, w.Code, w.Body)
		}
	}

	// The list of triggers shows them and edits none.
	rows := schedules()
	body = `{"name":"x","action":"job","job":"sync","id":""}`
	if w := sendJSON("/api/webhooks/triggers", r.session, body); w.Code < 400 {
		t.Fatalf("saved from the settings: %d %s", w.Code, w.Body)
	}
	if len(rows) != 2 || len(schedules()) != 2 {
		t.Fatal("the list of triggers changed", schedules())
	}

	// The job leaves the recipe: the schedule stays and is said to be so.
	recipe.Jobs(t, "backup", "prune")
	body = get()
	hasAll(t, "gone", body, "data-schedule-gone", "from the stack file")
	hasAll(t, "gone run", page("POST", tab+"/run", only, http.StatusConflict), "Nothing was started.")
	recipe.Unreadable(t)
	body = get()
	hasAll(t, "unreadable", body, "data-jobs-unknown", `data-job-schedule="sync"`)
	lacks(t, body, "data-schedule-gone", "data-schedule-add")

	hasAll(t, "removed", page("POST", tab+"/remove", only, 200), "Schedule removed.")
	page("POST", tab+"/remove", only, http.StatusNotFound)
	if rows := schedules(); len(rows) != 1 || rows[0].Job != "prune" {
		t.Fatal(rows)
	}
}

// A run that did not happen is in what needs attention and in what the alerts
// are made of.
func TestScheduledJobNeedsAttention(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	d := &backupOnceDispatcher{result: webhooks.TriggerResult{Status: "rejected", Reason: "host_busy"}}
	r.handler.Webhooks, r.handler.Triggers = svc, d
	backupRecipe(t, r).Jobs(t, "sync")
	if w := r.post("/web/stacks/local/web/schedules", url.Values{"job": {"sync"}, "when": {"60"}, "at": {"00:15"}, "zone": {"UTC"}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ran := make(chan struct{}, 1)
	d.ran = func() { ran <- struct{}{} }
	stopped := make(chan error, 1)
	go func() { stopped <- svc.RunTriggers(ctx, d) }()
	// A worker may drop what was queued before it started.
	for done := false; !done; {
		r.post("/web/stacks/local/web/schedules/run", url.Values{"job": {"sync"}})
		select {
		case <-ran:
			done = true
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("nothing ran")
		}
	}
	for {
		facts, judged := r.handler.HeldFindings(ctx)
		if i := slices.IndexFunc(judged.Findings, func(f findings.Finding) bool { return f.Kind == findings.ScheduledJobFailed }); i >= 0 {
			if f := judged.Findings[i]; f.Subject.Job != "sync" || f.Reason != "The host was busy with other uploads." {
				t.Fatalf("%+v", f)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("not told: %+v %v", judged.Findings, facts.JobSchedules)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
