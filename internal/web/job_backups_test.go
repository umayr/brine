package web

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type backupFixtureDispatcher struct {
	hooksFixtureDispatcher
	refuse bool
}

func (d *backupFixtureDispatcher) Validate(context.Context, webhooks.Trigger) error {
	if d.refuse {
		return webhooks.ErrUnsupported
	}
	return nil
}
func (*backupFixtureDispatcher) BackupTargetID(*store.Stack) string { return "local_fixture" }

func TestStackBackupsPageAndAPI(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	get := func() string { return r.do("GET", "/web/stacks/local/web/backups", r.session, nil).Body.String() }
	// There is nothing to prove, or to warn of, before a backup succeeded.
	const unproven = "data-backup-unproven"
	if body := get(); strings.Contains(body, unproven) || !strings.Contains(body, "data-backup-off") {
		t.Fatalf("without webhooks: %s", body)
	}
	d := &backupFixtureDispatcher{}
	r.handler.Webhooks, r.handler.Triggers = svc, d
	if body := get(); strings.Contains(body, unproven) || !strings.Contains(body, "No backup scheduled") || strings.Contains(body, "data-backup-now") {
		t.Fatalf("unset: %s", body)
	}

	form := url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"Europe/London"}, "max_age_hours": {"36"}}
	// Only the owner's browser session changes anything; the owner's token may
	// run one and read it, as with jobs.
	for _, path := range []string{"/web/stacks/local/web/backups", "/web/stacks/local/web/backups/run", "/web/stacks/local/web/backups/remove"} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer()} {
			if w := r.do("POST", path, headers, form); w.Code < 400 {
				t.Fatalf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	for _, path := range []string{"/web/stacks/local/web/backups", "/api/stacks/local/web/backup"} {
		if w := r.do("GET", path, nil, nil); w.Code < 300 {
			t.Fatalf("signed out %s: %d", path, w.Code)
		}
	}
	if w := r.do("POST", "/api/stacks/local/web/backup", nil, nil); w.Code < 400 {
		t.Fatalf("signed out run: %d", w.Code)
	}
	if rows, _ := svc.Triggers(context.Background()); len(rows) != 0 {
		t.Fatal("a refused request saved", rows)
	}
	if w := r.post("/web/stacks/local/web/backups/run", nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no backup schedule") {
		t.Fatalf("run unset: %d %s", w.Code, w.Body.String())
	}
	d.refuse = true
	if w := r.post("/web/stacks/local/web/backups", form); w.Code != http.StatusForbidden {
		t.Fatalf("refused target: %d %s", w.Code, w.Body.String())
	}
	d.refuse = false
	bad := url.Values{"job": {"backup"}, "at": {"3am"}, "zone": {"UTC"}, "max_age_hours": {"36"}}
	if w := r.post("/web/stacks/local/web/backups", bad); w.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d", w.Code)
	}

	if w := r.post("/web/stacks/local/web/backups", form); w.Code != 200 || !strings.Contains(w.Body.String(), "Schedule saved") || !strings.Contains(w.Body.String(), "No run yet") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w := r.post("/web/stacks/local/web/backups", form); w.Code != 200 {
		t.Fatalf("save again: %d %s", w.Code, w.Body.String())
	}
	if w := r.post("/web/stacks/local/web/backups/run", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "queued. Refresh to see its result.") {
		t.Fatalf("run: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("POST", "/api/stacks/local/web/backup", hostsBearer(), nil); w.Code != http.StatusConflict {
		t.Fatalf("busy: %d %s", w.Code, w.Body.String())
	}
	body := r.do("GET", "/api/stacks/local/web/backup", hostsBearer(), nil).Body.String()
	for _, want := range []string{`"job":"backup"`, `"status":"accepted"`, `"restore_proven":false`, `"backup_id":"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("API lacks %s: %s", want, body)
		}
	}

	if w := r.post("/web/stacks/local/web/backups/remove", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "No backup scheduled") {
		t.Fatalf("remove: %d %s", w.Code, w.Body.String())
	}
}

func TestStackBackupAttention(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	run := func(status webhooks.RequestStatus, outcome webhooks.Outcome, age time.Duration) *webhooks.IncomingRequest {
		return &webhooks.IncomingRequest{Status: status, Outcome: outcome, CreatedAt: now.Add(-age)}
	}
	for name, tc := range map[string]struct {
		last *webhooks.IncomingRequest
		age  time.Duration // of the schedule
		kind string
	}{
		"new":               {nil, time.Hour, ""},
		"never ran":         {nil, 48 * time.Hour, "No backup recorded"},
		"fresh":             {run("completed", "success", time.Hour), 48 * time.Hour, ""},
		"old":               {run("completed", "success", 37*time.Hour), 48 * time.Hour, "Backup overdue"},
		"failed":            {run("completed", "failure", time.Hour), time.Hour, "Backup failed"},
		"refused":           {run("rejected", "", time.Hour), time.Hour, "Backup did not run"},
		"skipped":           {run("cancelled", "", time.Hour), time.Hour, "Backup skipped"},
		"unknown":           {run("unknown", "unknown", time.Hour), time.Hour, "Backup outcome unknown"},
		"inspected":         {run("resolved", "unknown", time.Hour), time.Hour, "Backup outcome unknown"},
		"completed no word": {run("completed", "", time.Hour), time.Hour, "Backup outcome unknown"},
		"running":           {run("running", "", time.Minute), time.Hour, ""},
	} {
		b := stackBackup{Stack: "web", Last: tc.last, Schedule: webhooks.Trigger{Enabled: true, Job: "backup", MaxAgeHours: 36, CreatedAt: now.Add(-tc.age)}}
		items := stackBackupAttention(attentionInput{Now: now, StackBackups: []stackBackup{b}})
		got := ""
		if len(items) > 0 {
			got = items[0].Kind
		}
		if got != tc.kind {
			t.Errorf("%s: %q, want %q", name, got, tc.kind)
		}
	}
	if items := stackBackupAttention(attentionInput{Now: now, StackBackupsUnavailable: true}); len(items) != 1 || items[0].Sev != attentionUnknown {
		t.Fatal(items)
	}
}

type backupOnceDispatcher struct {
	backupFixtureDispatcher
	result webhooks.TriggerResult
	ran    context.CancelFunc
}

func (d *backupOnceDispatcher) Execute(context.Context, webhooks.Trigger, webhooks.IncomingRequest) webhooks.TriggerResult {
	defer d.ran()
	return d.result
}

func TestStackBackupMetrics(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	d := &backupOnceDispatcher{}
	r.handler.Webhooks, r.handler.Triggers = svc, d
	r.handler.Metrics = true
	lacks(t, r.scrape(), "brine_stack_backup_readable{", "brine_stack_last_backup")

	if w := r.post("/web/stacks/local/web/backups", url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"UTC"}, "max_age_hours": {"36"}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	body := r.scrape()
	hasSamples(t, body, `brine_stack_backup_readable{host="local",stack="web"} 1`)
	lacks(t, body, "brine_stack_last_backup")

	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := svc.BackupTrigger(context.Background(), webhooks.StackID("web", stack.CreatedAt))
	if err != nil || schedule == nil {
		t.Fatal(schedule, err)
	}
	// run is one "Back up now" answered with result. A worker may drop what was
	// queued before it started; only then is it asked for again, so that no
	// second request is left behind the one that ran.
	run := func(result webhooks.TriggerResult) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		d.result, d.ran = result, cancel
		stopped := make(chan error, 1)
		go func() { stopped <- svc.RunTriggers(ctx, d) }()
		r.post("/web/stacks/local/web/backups/run", nil)
		for running := true; running; {
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
				running = false
			case <-time.After(20 * time.Millisecond):
				last, err := svc.LastBackup(context.Background(), schedule.ID)
				if err != nil {
					t.Fatal(err)
				}
				if ctx.Err() == nil && last.Status != "accepted" && last.Status != "running" {
					r.post("/web/stacks/local/web/backups/run", nil)
				}
			}
		}
		return r.scrape()
	}
	body = run(webhooks.TriggerResult{Status: "rejected", Reason: "host_busy"})
	hasSamples(t, body, `brine_stack_last_backup_info{host="local",stack="web",result="did_not_run"} 1`, `brine_stack_last_backup_timestamp_seconds{host="local",stack="web"} `)
	lacks(t, body, "brine_stack_last_backup_success")
	if page := r.do("GET", "/web/stacks/local/web/backups", r.session, nil).Body.String(); !strings.Contains(page, "The host was busy with other uploads.") {
		t.Fatal(page)
	}
	body = run(webhooks.TriggerResult{Status: "completed", Outcome: "success"})
	hasSamples(t, body, `brine_stack_last_backup_info{host="local",stack="web",result="succeeded"} 1`, `brine_stack_last_backup_success_timestamp_seconds{host="local",stack="web"} `)
	body = run(webhooks.TriggerResult{Status: "completed", Outcome: "failure"})
	hasSamples(t, body, `brine_stack_last_backup_info{host="local",stack="web",result="failed"} 1`, `brine_stack_last_backup_success_timestamp_seconds{host="local",stack="web"} `)
}
