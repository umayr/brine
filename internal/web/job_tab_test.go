package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// stackJobsFake answers for the jobs of stacks and records what it is asked to
// do.
type stackJobsFake struct {
	jobs                      map[string][]StackJob
	runs                      map[string][]host.JobRunRecord
	log, why                  string
	logState                  host.JobLogState
	listErr, runsErr, logErr  error
	actErr                    error
	asked                     []string
	listErrAfterAct, hasActed bool
	after                     func() // runs as an action is asked for
}

func (f *stackJobsFake) Has(st *store.Stack) bool {
	return f.listErr != nil || len(f.jobs[st.Name]) > 0
}
func (f *stackJobsFake) Jobs(_ context.Context, st *store.Stack) ([]StackJob, error) {
	if f.listErrAfterAct && f.hasActed {
		return nil, ErrJobsNoAnswer
	}
	return f.jobs[st.Name], f.listErr
}
func (f *stackJobsFake) Runs(_ context.Context, _ *store.Stack, job string) ([]host.JobRunRecord, error) {
	return f.runs[job], f.runsErr
}
func (f *stackJobsFake) Log(_ context.Context, st *store.Stack, job, run string) (JobOutput, error) {
	f.asked = append(f.asked, "log "+st.Name+" "+job+" "+run)
	return JobOutput{Text: f.log, State: cmp.Or(f.logState, host.JobLogKept), Why: f.why}, f.logErr
}
func (f *stackJobsFake) did(st *store.Stack, what ...string) error {
	f.hasActed = true
	f.asked = append(f.asked, strings.Join(append(what, st.Name), " "))
	if f.after != nil {
		f.after()
	}
	return f.actErr
}
func (f *stackJobsFake) Run(_ context.Context, st *store.Stack, job, actor string) error {
	if actor == "" {
		return errors.New("nobody asked")
	}
	return f.did(st, "run", job)
}
func (f *stackJobsFake) Stop(_ context.Context, st *store.Stack, job, run, _ string) error {
	return f.did(st, "stop", job, run)
}
func (f *stackJobsFake) Pause(_ context.Context, st *store.Stack, job, actor string) error {
	return f.did(st, "pause", job, actor)
}
func (f *stackJobsFake) Resume(_ context.Context, st *store.Stack, job string) error {
	return f.did(st, "resume", job)
}
func (f *stackJobsFake) PauseSave(_ context.Context, st *store.Stack, service, actor string) error {
	return f.did(st, "pause save", service, actor)
}
func (f *stackJobsFake) ResumeSave(_ context.Context, st *store.Stack, service string) error {
	return f.did(st, "resume save", service)
}
func TestStackJobsTab(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.Create(t, r.store, "other", "amends \"x\"\n")
	const page, tab = "/stacks/local/web", "/web/stacks/local/web/job-tab"
	get := func(path string) *httptest.ResponseRecorder { return r.do("GET", path, r.session, nil) }
	hasTab := func() bool { return strings.Contains(get(page).Body.String(), `id="tab-Jobs"`) }

	// Without anything that answers for jobs there is no tab, and nothing to ask.
	r.handler.StackJobs = nil
	if hasTab() {
		t.Fatal("a tab without StackJobs")
	}
	if w := get(tab); w.Code != http.StatusNotFound {
		t.Fatalf("without StackJobs: %d", w.Code)
	}

	current := host.JobRunRecord{ID: "r2", Job: "sync", State: host.JobRunRunning, Cause: host.JobRunBySchedule, Started: time.Now().Add(-time.Minute)}
	f := &stackJobsFake{log: "<script>alert(1)</script> done",
		jobs: map[string][]StackJob{
			"web": {
				{JobStatus: host.JobStatus{Name: "sync", Current: &current}, Schedule: "every 30 min"},
				{JobStatus: host.JobStatus{Name: "byhand", Manual: true}},
			},
			"other": {{JobStatus: host.JobStatus{Name: "foreign"}, Schedule: "daily 03:15"}},
		},
		runs: map[string][]host.JobRunRecord{
			"sync":    {current, {ID: "r1", Job: "sync", State: host.JobRunSucceeded, Log: host.JobLogKept}},
			"foreign": {{ID: "f1", Job: "foreign", State: host.JobRunSucceeded}},
		},
	}
	r.handler.StackJobs = f
	if !hasTab() {
		t.Fatal("no tab")
	}
	body := get(tab).Body.String()
	for _, want := range []string{`data-job="sync" data-job-busy`, `data-job="byhand">`, "by hand", "/job-tab/sync/stop", "/job-tab/byhand/run", "/job-tab/sync/runs/r1/log"} {
		if !strings.Contains(body, want) {
			t.Errorf("the tab lacks %q", want)
		}
	}
	// Another stack's job is not shown.
	for _, never := range []string{"foreign"} {
		if strings.Contains(body, never) {
			t.Errorf("the tab has %q", never)
		}
	}

	if body := get(tab + "/sync/runs/r1/log").Body.String(); !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt; done") {
		t.Errorf("log: %s", body)
	}
	f.asked = nil
	// Another stack's job, and another job's run, are not found, and nothing is
	// asked of them.
	for _, path := range []string{"/foreign/runs/f1/log", "/sync/runs/f1/log", "/gone/runs/r1/log"} {
		if w := get(tab + path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/foreign/run", "/foreign/stop", "/foreign/pause", "/foreign/resume"} {
		if w := r.post(tab+path, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := r.post("/web/stacks/local/absent/job-tab/sync/run", nil); w.Code != http.StatusNotFound {
		t.Errorf("a stack that is not there: %d", w.Code)
	}
	// Only a browser session with its CSRF token changes anything, and no token
	// reads.
	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for _, path := range []string{"/sync/run", "/sync/stop", "/sync/pause", "/sync/resume"} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "API token": hostsBearer(), "no CSRF": noCSRF} {
			if w := r.do("POST", tab+path, headers, url.Values{"run": {"r2"}}); w.Code < 300 {
				t.Errorf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	for _, path := range []string{tab, tab + "/sync/runs/r1/log"} {
		if w := r.do("GET", path, nil, nil); w.Code < 300 {
			t.Errorf("signed out %s: %d", path, w.Code)
		}
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked: %q", f.asked)
	}

	// Each action asks once and answers with the job's row.
	for _, c := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/byhand/run", nil, "run byhand web"},
		{"/sync/stop", url.Values{"run": {"r2"}}, "stop sync r2 web"},
		{"/sync/pause", nil, "pause sync admin web"},
		{"/sync/resume", nil, "resume sync web"},
	} {
		f.asked = nil
		w := r.post(tab+c.path, c.form)
		if w.Code != 200 || !slices.Equal(f.asked, []string{c.want}) || !strings.HasPrefix(strings.TrimSpace(w.Body.String()), "<li ") || strings.Contains(w.Body.String(), "data-job-refusal") {
			t.Errorf("%s: %d %q %s", c.path, w.Code, f.asked, w.Body)
		}
	}
	// The run the page showed is the only one it stops.
	f.asked = nil
	if body := r.post(tab+"/sync/stop", url.Values{"run": {"r1"}}).Body.String(); !strings.Contains(body, "That run has already ended.") {
		t.Errorf("stale stop: %s", body)
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked: %q", f.asked)
	}

	// What was refused is said, and what is not known is not called done. No
	// error of another kind is shown.
	for _, c := range []struct {
		err  error
		want string
	}{
		{JobRefusal("The image is not pulled."), "The image is not pulled."},
		{ErrJobsNoAnswer, "The host did not answer, so whether it was done is not known."},
		{errors.New("password=hunter2"), "Whether it was done is not known."},
	} {
		f.actErr = c.err
		body := r.post(tab+"/byhand/run", nil).Body.String()
		if !strings.Contains(body, c.want) || !strings.Contains(body, "data-job-refusal") || strings.Contains(body, "hunter2") {
			t.Errorf("%v: %s", c.err, body)
		}
	}
	// Where the row cannot be read again, the list says so and keeps the answer.
	f.actErr, f.listErrAfterAct, f.hasActed = nil, true, false
	w := r.post(tab+"/byhand/run", nil)
	if w.Header().Get("HX-Retarget") != "[data-job-tab]" || !strings.Contains(w.Body.String(), "Host does not answer") {
		t.Errorf("unread after: %v %s", w.Header(), w.Body)
	}
	f.listErrAfterAct = false
	// A job that a deploy took away meanwhile leaves the list without it.
	kept := f.jobs["web"]
	f.after = func() { f.jobs["web"] = kept[:1] }
	w = r.post(tab+"/byhand/run", nil)
	if body := w.Body.String(); w.Header().Get("HX-Retarget") != "[data-job-tab]" || !strings.Contains(body, `data-job="sync"`) || strings.Contains(body, "not readable") {
		t.Errorf("job gone: %v %s", w.Header(), body)
	}
	f.after, f.jobs["web"] = nil, kept

	// Jobs that are not known are not "no jobs": the tab stays and says so.
	for _, c := range []struct {
		err  error
		want string
	}{{errors.New("records of hunter2"), "Jobs not readable"}, {ErrJobsNoAnswer, "Host does not answer"}} {
		f.listErr = c.err
		if body := get(tab).Body.String(); !hasTab() || !strings.Contains(body, c.want) || strings.Contains(body, "hunter2") || strings.Contains(body, "No jobs") {
			t.Errorf("%v: %s", c.err, body)
		}
		f.asked = nil
		if body := r.post(tab+"/byhand/run", nil).Body.String(); len(f.asked) != 0 || !strings.Contains(body, "Nothing was done") {
			t.Errorf("run of jobs not read: %q %s", f.asked, body)
		}
		if body := get(tab + "/sync/runs/r1/log").Body.String(); !strings.Contains(body, "Retry") {
			t.Errorf("log of jobs not read: %s", body)
		}
	}
	f.listErr, f.runsErr = nil, errors.New("unread")
	if body := get(tab).Body.String(); !strings.Contains(body, "Runs not readable") || strings.Contains(body, "No runs</p>") {
		t.Errorf("runs unread: %s", body)
	}
	f.runsErr, f.logErr = nil, errors.New("hunter2")
	if body := get(tab + "/sync/runs/r1/log").Body.String(); !strings.Contains(body, "Log not readable") || strings.Contains(body, "hunter2") {
		t.Errorf("log unread: %s", body)
	}
	f.jobs["web"] = nil
	if hasTab() {
		t.Error("a tab for a stack without jobs")
	}
}

func TestStackJobRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	code := 1
	run := func(state host.JobRunState, with ...func(*host.JobRunRecord)) host.JobRunRecord {
		r := host.JobRunRecord{ID: "r1", Job: "media-sync", State: state, Cause: host.JobRunBySchedule, Asked: ago(time.Hour), Started: ago(time.Hour), Ended: ago(54 * time.Minute)}
		if !state.Ended() {
			r.Ended = time.Time{}
		}
		for _, f := range with {
			f(&r)
		}
		return r
	}
	exited := func(r *host.JobRunRecord) {
		r.Reason, r.ExitCode, r.Attempt, r.Attempts, r.Log = host.ReasonExited, &code, 2, 2, host.JobLogCut
	}
	noStart := func(r *host.JobRunRecord) {
		r.Started, r.Ended = time.Time{}, time.Time{}
		r.Reason, r.About, r.Detail = host.ReasonImageUnavailable, &host.Resource{Kind: host.Image, Name: "example.com/posters:2"}, "manifest unknown"
	}
	for _, c := range []struct {
		name        string
		job         StackJob
		run         *host.JobRunRecord
		mark, label string
		note, next  string
		says        []string
	}{
		{name: "waiting", run: ptr(run(host.JobRunWaiting, func(r *host.JobRunRecord) { r.WaitsFor = &host.Resource{Kind: host.Container, Service: "db"} })),
			mark: "waiting", label: "Waiting", note: "waits for service db", next: "waiting", says: []string{"waits for service db"}},
		{name: "waiting for a job", run: ptr(run(host.JobRunWaiting, func(r *host.JobRunRecord) { r.WaitsFor = &host.Resource{Kind: host.JobRun, Name: "scan"} })),
			mark: "waiting", label: "Waiting", note: "waits for job scan", next: "waiting"},
		{name: "running", run: ptr(run(host.JobRunRunning)), mark: "running", label: "Running", next: "running 1 h 00 min", says: []string{"1 h 00 min so far"}},
		{name: "stopping", run: ptr(run(host.JobRunRunning, func(r *host.JobRunRecord) { r.StoppedBy = "sam" })), mark: "running", label: "Stopping", next: "stopping", says: []string{`data-job-act="stop" disabled`}},
		{name: "succeeded", run: ptr(run(host.JobRunSucceeded, func(r *host.JobRunRecord) { r.Log = host.JobLogKept })),
			job: StackJob{Schedule: "daily 07:40", Next: time.Date(2026, 3, 11, 7, 40, 0, 0, time.UTC)}, mark: "ok", label: "Succeeded", next: "tomorrow 07:40", says: []string{"schedule", "6 min"}},
		{name: "failed", run: ptr(run(host.JobRunFailed, exited)), job: StackJob{JobStatus: host.JobStatus{Succeeded: ago(24 * time.Hour)}},
			mark: "wrong", label: "Failed", note: "exited with 1", next: "by hand", says: []string{"last success", "Exit code", "2 of 2", "Only the end is kept"}},
		{name: "timed out", run: ptr(run(host.JobRunFailed, func(r *host.JobRunRecord) { r.Reason, r.Log = host.ReasonTimeout, host.JobLogUnavailable })),
			mark: "wrong", label: "Failed", note: "timed out", next: "by hand", says: []string{"Log unavailable", "timed out"}},
		{name: "did not start", run: ptr(run(host.JobRunFailed, noStart)), mark: "wrong", label: "Did not start", note: "image not pulled", next: "by hand",
			says: []string{"Did not start", "Image", "example.com/posters:2", "manifest unknown", "No log kept"}},
		{name: "stopped by a person", run: ptr(run(host.JobRunStopped, func(r *host.JobRunRecord) { r.StoppedBy = "sam" })),
			mark: "off", label: "Stopped", next: "by hand", says: []string{"by sam"}},
		{name: "stopped by a deploy", run: ptr(run(host.JobRunStopped, func(r *host.JobRunRecord) { r.StoppedByDeploy, r.Replacement = "d1", "gone" })),
			mark: "off", label: "Stopped", next: "by hand", says: []string{"by the deploy of <time data-clock", "Started again", "after the deploy"}},
		{name: "unknown", run: ptr(run(host.JobRunUnknown)), mark: "unknown", label: "Unknown", note: "outcome unknown", next: "by hand"},
		{name: "schedule that does not run", run: ptr(run(host.JobRunSucceeded)), job: StackJob{Schedule: "daily at 03:15 (UTC)", Off: "schedule off"}, mark: "ok", label: "Succeeded", next: "schedule off"},
		{name: "paused", run: ptr(run(host.JobRunSucceeded)), job: StackJob{InRecipe: true, Schedule: "sunday 09:00", Zone: "Europe/Berlin", Paused: &deploys.Pause{By: "maya", At: ago(48 * time.Hour)}},
			mark: "off", label: "Paused", next: "paused", says: []string{"<dt>Time zone</dt><dd>Europe/Berlin</dd>", "by maya", `data-job-act="resume"`, "/job-tab/media-sync/resume"}},
		{name: "paused by nobody known", run: ptr(run(host.JobRunFailed, exited)), job: StackJob{InRecipe: true, Schedule: "sunday 09:00", Paused: &deploys.Pause{}},
			mark: "wrong", label: "Failed", note: "exited with 1", next: "paused", says: []string{"by someone", `data-job-act="resume"`}},
		{name: "missed", run: ptr(run(host.JobRunSucceeded)), job: StackJob{InRecipe: true, Schedule: "daily 07:40", Next: time.Date(2026, 3, 11, 7, 40, 0, 0, time.UTC), Due: ago(time.Minute), DueWhy: "host_not_connected"},
			mark: "unknown", label: "Missed", note: "missed " + findings.PastTime(ago(time.Minute), now) + ", the host is not connected", next: "tomorrow 07:40", says: []string{`data-job-act="pause"`}},
		{name: "missed, then run by hand", run: ptr(run(host.JobRunSucceeded)), job: StackJob{InRecipe: true, Schedule: "daily 07:40", Due: ago(48 * time.Hour), DueWhy: "host_not_connected"},
			mark: "ok", label: "Succeeded", next: "next unknown"},
		{name: "missed, then failed by hand", run: ptr(run(host.JobRunFailed, exited)), job: StackJob{InRecipe: true, Schedule: "daily 07:40", Due: ago(48 * time.Hour), DueWhy: "host_not_connected"},
			mark: "wrong", label: "Failed", note: "exited with 1", next: "next unknown"},
		{name: "missed while it runs", run: ptr(run(host.JobRunRunning)), job: StackJob{InRecipe: true, Schedule: "daily 07:40", Due: ago(time.Minute), DueWhy: "host_not_connected"},
			mark: "running", label: "Running", next: "running 1 h 00 min", says: []string{`data-job-act="stop"`, `data-job-act="pause"`}},
		{name: "left out by the schedule", run: ptr(run(host.JobRunSucceeded)), job: StackJob{InRecipe: true, Schedule: "every 30 min", Due: ago(time.Hour), DueWhy: "job_running"},
			mark: "ok", label: "Succeeded", next: "next unknown", says: []string{findings.PastTime(ago(time.Hour), now) + ", still ran"}},
		{name: "left out for a deploy", run: ptr(run(host.JobRunSucceeded)), job: StackJob{InRecipe: true, Schedule: "every 30 min", Due: ago(time.Hour), DueWhy: "held_for_deploy"},
			mark: "ok", label: "Succeeded", next: "next unknown", says: []string{"a deploy waited"}},
		{name: "no longer in the recipe", job: StackJob{JobStatus: host.JobStatus{Removed: true}}, mark: "off", label: "No runs", next: "removed"},
		{name: "no runs", job: StackJob{Schedule: "daily 03:15"}, mark: "off", label: "No runs", next: "next unknown", says: []string{"No runs</p>", "not known"}},
		{name: "usual length", job: StackJob{JobStatus: host.JobStatus{Usual: 48 * time.Second, OnDeploy: host.JobWait}},
			mark: "off", label: "No runs", next: "by hand", says: []string{"48 s", "<dd>waits</dd>"}},
	} {
		job := c.job
		job.Name = "media-sync"
		var runs []host.JobRunRecord
		if c.run != nil {
			runs = []host.JobRunRecord{*c.run}
			if c.run.State.Ended() {
				job.Last = c.run
			} else {
				job.Current = c.run
			}
		}
		row := newJobRow(job, runs, false, now)
		if row.Mark != c.mark || row.Label != c.label || row.Note != c.note || row.Next != c.next {
			t.Errorf("%s: %q %q %q %q, want %q %q %q %q", c.name, row.Mark, row.Label, row.Note, row.Next, c.mark, c.label, c.note, c.next)
		}
		row.Ref = "local/web"
		w := httptest.NewRecorder()
		(&Handler{}).render(w, "job-row", row)
		for _, want := range c.says {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s: no %q in %s", c.name, want, w.Body)
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestJobRowsOfARole(t *testing.T) {
	t.Parallel()
	job := StackJob{JobStatus: host.JobStatus{Name: "media-sync"}, Schedule: "daily 03:15"}
	for _, c := range []struct {
		may may
		run bool
	}{{may{}, true}, {may{belowOwner: true}, true}, {may{belowDeployer: true, belowOwner: true}, false}} {
		row := newJobRow(job, nil, false, time.Now())
		row.may, row.Ref = c.may, "local/web"
		w := httptest.NewRecorder()
		(&Handler{}).render(w, "job-row", row)
		if got := strings.Contains(w.Body.String(), `data-job-act="run"`); got != c.run {
			t.Errorf("%+v: Run now %v", c.may, got)
		}
	}
}

func TestRecipeScheduleWords(t *testing.T) {
	t.Parallel()
	for want, s := range map[string]host.JobSchedule{
		"every 30 min":         {Every: 30 * time.Minute},
		"every 6 h from 02:15": {Every: 6 * time.Hour, At: "02:15"},
		"daily 07:40":          {At: "07:40"},
		"sunday 09:00":         {At: "09:00", Day: "sunday"},
	} {
		if got := recipeSchedule(s); got != want {
			t.Errorf("%+v: %q, want %q", s, got, want)
		}
	}
}

func TestJobNextWords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 23, 30, 0, 0, time.UTC) // a Tuesday
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{now.Add(-time.Minute), "due"},
		{now.Add(10 * time.Minute), "today 23:40"},
		{now.Add(time.Hour), "tomorrow 00:30"},
		{now.Add(5 * 24 * time.Hour), "sunday 23:30"},
		{now.Add(30 * 24 * time.Hour), "9 Apr 23:30"},
		// The day is that of the schedule's time zone, where it is already the 11th.
		{now.Add(time.Hour).In(time.FixedZone("east", 3600)), "today 01:30"},
	} {
		if got := nextWords(c.at, now); got != c.want {
			t.Errorf("%v: %q, want %q", c.at, got, c.want)
		}
	}
}

// A scheduled save is a row of the tab under its service's name, apart from a
// job of that name. Only a signed-in browser with its CSRF token pauses it.
func TestStackJobsTabOfASave(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	const tab, save = "/web/stacks/local/web/job-tab", "/web/stacks/local/web/save-tab/db"
	saved := host.JobRunRecord{ID: "s1", State: host.JobRunSucceeded, Asked: time.Now().Add(-time.Hour), Started: time.Now().Add(-time.Hour)}
	f := &stackJobsFake{jobs: map[string][]StackJob{"web": {
		{JobStatus: host.JobStatus{Name: "db", Manual: true}},
		{JobStatus: host.JobStatus{Name: "db", Last: &saved, Succeeded: saved.Asked}, Save: true, InRecipe: true, Schedule: "daily 03:00", Zone: "UTC"},
		{JobStatus: host.JobStatus{Name: "files"}, Save: true, InRecipe: true, Schedule: "daily 04:00", Paused: &deploys.Pause{By: "maya"}},
	}}, runs: map[string][]host.JobRunRecord{}}
	r.handler.StackJobs = f

	body := r.do("GET", tab, r.session, nil).Body.String()
	for _, want := range []string{`data-job="db"`, `data-save="db"`, `id="save-db-row"`, `id="job-db-row"`, "Save · daily 03:00", "Last saved",
		`aria-label="Pause save of db"`, "/save-tab/db/pause", `aria-label="Resume save of files"`, "/save-tab/files/resume"} {
		if !strings.Contains(body, want) {
			t.Errorf("the tab lacks %q: %s", want, body)
		}
	}
	for _, never := range []string{"/job-tab/files/run", "/job-tab/files/pause"} {
		if strings.Contains(body, never) {
			t.Errorf("the tab has %q", never)
		}
	}

	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for _, path := range []string{"/pause", "/resume"} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "API token": hostsBearer(), "no CSRF": noCSRF} {
			if w := r.do("POST", save+path, headers, url.Values{}); w.Code < 300 {
				t.Errorf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	for _, path := range []string{"/web/stacks/local/web/save-tab/gone/pause", "/web/stacks/local/absent/save-tab/db/pause"} {
		if w := r.post(path, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked: %q", f.asked)
	}
	for _, c := range []struct{ path, want string }{
		{save + "/pause", "pause save db admin web"},
		{save + "/resume", "resume save db web"},
		{tab + "/db/pause", "pause db admin web"},
	} {
		f.asked = nil
		w := r.post(c.path, nil)
		if w.Code != 200 || !slices.Equal(f.asked, []string{c.want}) || !strings.HasPrefix(strings.TrimSpace(w.Body.String()), "<li ") {
			t.Errorf("%s: %d %q %s", c.path, w.Code, f.asked, w.Body)
		}
	}
}

func TestTheRowOfASave(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	sent := ago(time.Hour)
	of := func(outcome hostdeploy.Outcome) *host.JobRunRecord {
		run := saveRun(&hostdeploy.Record{Action: hostdeploy.ActionSave, Outcome: outcome, SentAt: &sent})
		return &run
	}
	for _, c := range []struct {
		name                    string
		job                     StackJob
		mark, label, note, next string
	}{
		{name: "never saved", job: StackJob{}, mark: "off", label: "Not saved yet", next: "next unknown"},
		{name: "succeeded", job: StackJob{JobStatus: host.JobStatus{Last: of(hostdeploy.OutcomeSucceeded)}}, mark: "ok", label: "Succeeded", next: "next unknown"},
		{name: "failed", job: StackJob{JobStatus: host.JobStatus{Last: of(hostdeploy.OutcomeFailed)}}, mark: "wrong", label: "Failed", note: "failed", next: "next unknown"},
		{name: "unknown", job: StackJob{JobStatus: host.JobStatus{Last: of(hostdeploy.OutcomeUnknown)}}, mark: "unknown", label: "Unknown", note: "outcome unknown", next: "next unknown"},
		{name: "running", job: StackJob{JobStatus: host.JobStatus{Current: of("")}}, mark: "running", label: "Running", next: "running 1 h 00 min"},
		{name: "missed", job: StackJob{Due: ago(time.Minute), DueWhy: "stack_busy"}, mark: "unknown", label: "Missed",
			note: "missed " + findings.PastTime(ago(time.Minute), now) + ", " + waitReason("stack_busy"), next: "next unknown"},
		{name: "records unread", job: StackJob{SaveUnread: true}, mark: "unknown", label: "Saves not readable", note: "saves not readable", next: "next unknown"},
	} {
		job := c.job
		job.Name, job.Save, job.InRecipe, job.Schedule = "db", true, true, "daily 03:00"
		row := newJobRow(job, nil, job.SaveUnread, now)
		if row.Mark != c.mark || row.Label != c.label || row.Note != c.note || row.Next != c.next {
			t.Errorf("%s: %q %q %q %q, want %q %q %q %q", c.name, row.Mark, row.Label, row.Note, row.Next, c.mark, c.label, c.note, c.next)
		}
	}
}
