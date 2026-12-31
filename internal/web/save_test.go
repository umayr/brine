package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// saveRig is the rig with "web" deployed on h1, a service of it to save and
// running, and the deploy's files kept on the host.
func saveRig(t *testing.T) (*deployRig, *hostdeploy.Record) {
	t.Helper()
	r := newDeployRig(t)
	r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}})
	r.host.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
	// Its snapshot commands run in the same image.
	r.host.Images[0].Snapshots = []string{"web"}
	deployed := r.apply(t, r.plan(nil))
	r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: deployed.SnapshotID, Stack: "web", Digest: deployed.ArchiveDigest}}
	r.host.Existing = []*agentapi.Container{{Id: "c1", Name: "web-app", Stack: "web", State: "running",
		Labels: map[string]string{"dill.stack": "web", "dill.service": "web"}}}
	return r, deployed
}

func (r *deployRig) save() (hostdeploy.AutomateResult, error) {
	return r.handler.Deploys.SaveData(context.Background(), "web", nil)
}

// A save runs the files of the last deploy, not the source as it is now, and
// is no deploy itself.
func TestSaveSendsTheDeployedFiles(t *testing.T) {
	t.Parallel()
	r, deployed := saveRig(t)
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", "amends \"x\"\n// never deployed\n"))
	uploads := r.host.Uploads
	got, err := r.save()
	if err != nil || !got.Sent || got.Record.Outcome != hostdeploy.OutcomeSucceeded || got.Record.Succeeded() {
		t.Fatalf("save: %v %+v", err, got.Record)
	}
	sent := r.host.Applied.GetRequest()
	if sent.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_SAVE || r.host.Uploads != uploads ||
		sent.GetRecipe().GetSnapshotId() != deployed.SnapshotID || len(sent.GetImages()) != 0 ||
		sent.GetRecipe().GetEntrypoint() != r.host.PlanReqs[0].GetRequest().GetRecipe().GetEntrypoint() {
		t.Fatalf("sent: %v, %d uploads", sent, r.host.Uploads-uploads)
	}
	if got.Record.ActionName() != hostdeploy.ActionSave || got.Record.Base != deployed.RequestID {
		t.Fatalf("record: %+v", got.Record)
	}
	hasAll(t, "history", r.history(), "Backed up", "stack backup")
	// What it saved is offered for restore as other snapshots are.
	r.host.Saved = []*agentapi.DataSnapshot{{Id: savedID, Service: "web", State: "saved", ImageId: "sha256:old", Kind: "scheduled", RequestId: got.Record.RequestID}}
	hasAll(t, "snapshots", r.savedPage(), "data-snapshot-restore", "web:"+savedID)
	// The next one still takes the deploy, not the save.
	if got, err = r.save(); err != nil || got.Record.Base != deployed.RequestID {
		t.Fatalf("second save: %v %+v", err, got.Record)
	}
	// Nobody reviews a save.
	plans := len(r.host.PlanReqs)
	if body := r.plan(url.Values{"action": {"save"}}); strings.Contains(body, "data-request=") || len(r.host.PlanReqs) != plans {
		t.Fatalf("a save was reviewed: %s", body)
	}
}

func TestSaveRefusals(t *testing.T) {
	t.Parallel()
	change := func(t *testing.T, r *deployRig, rec *hostdeploy.Record, f func(*hostdeploy.Record)) {
		t.Helper()
		f(rec)
		testutil.OK(t, r.svc.Store.Save(rec))
	}
	for name, c := range map[string]struct {
		set  func(*testing.T, *deployRig, *hostdeploy.Record)
		want error // nil for any error
	}{
		"deploy failed": {func(t *testing.T, r *deployRig, _ *hostdeploy.Record) {
			r.host.Outcome = hostdeploy.OutcomeFailed
			r.apply(t, r.plan(nil))
		}, hostdeploy.ErrSaveDeployFailed},
		"files gone": {func(_ *testing.T, r *deployRig, _ *hostdeploy.Record) { r.host.Snapshots = nil }, hostdeploy.ErrSaveFilesGone},
		"other engine": {func(t *testing.T, r *deployRig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.EngineID = "docker:two" })
		}, hostdeploy.ErrEngineChanged},
		"variables changed": {func(t *testing.T, r *deployRig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.VariablesDigest = "other" })
		}, hostdeploy.ErrSaveVariables},
		"secrets changed": {func(t *testing.T, r *deployRig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.BindingsRevision++ })
		}, hostdeploy.ErrSaveSecrets},
		"no snapshot block": {func(_ *testing.T, r *deployRig, _ *hostdeploy.Record) {
			r.host.Refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "no service of the recipe has a snapshot block, so there is nothing to save"}
		}, hostdeploy.ErrNoSnapshotBlock},
		"nothing running": {func(_ *testing.T, r *deployRig, _ *hostdeploy.Record) { r.host.Existing[0].State = "exited" }, hostdeploy.ErrNothingRunning},
		"approval required of the deploy": {func(t *testing.T, r *deployRig, rec *hostdeploy.Record) {
			testutil.OK(t, r.store.SetApproval("web", true, "local"))
			change(t, r, rec, func(rec *hostdeploy.Record) { at := rec.SentAt.Add(48 * 60 * 60 * 1e9); rec.SentAt = &at })
		}, hostdeploy.ErrBackupWaits},
		"read-only host": {func(_ *testing.T, r *deployRig, _ *hostdeploy.Record) { r.host.ReadOnly = true }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, deployed := saveRig(t)
			c.set(t, r, deployed)
			applies := r.host.Applies
			got, err := r.save()
			if err == nil || got.Sent || r.host.Applies != applies || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("%v sent=%v applies=%d", err, got.Sent, r.host.Applies-applies)
			}
		})
	}
	t.Run("never deployed", func(t *testing.T) {
		t.Parallel()
		r := newDeployRig(t)
		r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}})
		if got, err := r.save(); !errors.Is(err, hostdeploy.ErrSaveNeverDeployed) || got.Sent || r.host.Applies != 0 {
			t.Fatal(err, got.Sent)
		}
	})
}

// Where approval is required, a save of an approved deploy needs no second
// person of its own.
func TestSaveOfAnApprovedDeployNeedsNobody(t *testing.T) {
	t.Parallel()
	r, deployed := saveRig(t)
	testutil.OK(t, r.store.SetApproval("web", true, "local"))
	at := deployed.SentAt.Add(48 * 60 * 60 * 1e9)
	deployed.SentAt, deployed.ApprovedBy = &at, "sso:alice"
	testutil.OK(t, r.svc.Store.Save(deployed))
	got, err := r.save()
	if err != nil || !got.Sent || got.Record.ApprovedBy != "" {
		t.Fatal(err, got.Sent)
	}
}

// A save whose answer was lost is neither succeeded nor failed, and nothing is
// sent over it.
func TestSaveWithALostAnswerIsNotSentAgain(t *testing.T) {
	t.Parallel()
	r, _ := saveRig(t)
	r.host.NoResult = true
	got, _ := r.save()
	if !got.Sent || got.Record.Outcome == hostdeploy.OutcomeSucceeded || got.Record.Outcome == hostdeploy.OutcomeFailed {
		t.Fatalf("%+v", got)
	}
	applies := r.host.Applies
	r.host.NoResult = false
	if again, err := r.save(); err == nil || again.Sent || r.host.Applies != applies {
		t.Fatal("sent again", err)
	}
}

// The stack's own data is scheduled on its page only, with no job, and each run
// is shown and measured as it ended.
func TestSaveSchedule(t *testing.T) {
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
	backupRecipe(t, r).Jobs(t, "backup")

	const tab = "/web/stacks/local/web/backups"
	form := func(of, job, day string) url.Values {
		return url.Values{"of": {of}, "job": {job}, "day": {day}, "at": {"03:00"}, "zone": {"UTC"}, "max_age_hours": {"200"}}
	}
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": {"Cookie": r.session["Cookie"]}} {
		if w := r.do("POST", tab, headers, form("data", "", "")); w.Code < 400 {
			t.Fatalf("%s: %d", who, w.Code)
		}
	}
	for name, f := range map[string]url.Values{
		"no job, not said to be data": form("", "", ""),
		"data with a job":             form("data", "backup", ""),
		"no such day":                 form("data", "", "monday"),
	} {
		if w := r.post(tab, f); w.Code < 400 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	id := webhooks.StackID("web", stack.CreatedAt)
	// The settings and API of triggers make no backup, with a job or without.
	body, err := json.Marshal(webhooks.Trigger{Name: "data", StackID: id, TargetID: "local_fixture", Action: webhooks.ActionBackup, Enabled: true,
		Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}})
	testutil.OK(t, err)
	req := httptest.NewRequest("POST", "/api/webhooks/triggers", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range r.session {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.router.ServeHTTP(w, req)
	if w.Code < 400 {
		t.Fatalf("a trigger of the API: %d %s", w.Code, w.Body.String())
	}
	if rows, err := svc.Triggers(context.Background()); err != nil || len(rows) != 0 {
		t.Fatal("a refused request saved", rows, err)
	}

	// Only a schedule that is there can be changed.
	oldSchedule(t, r, svc, "")
	if w := r.post(tab, form("data", "", "sun")); w.Code != 200 || !strings.Contains(w.Body.String(), "Schedule saved") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	hasAll(t, "API", r.do("GET", "/api/stacks/local/web/backup", hostsBearer(), nil).Body.String(), `"job":""`, `"day":"sun"`)
	schedule, err := svc.BackupTrigger(context.Background(), id)
	if err != nil || schedule == nil || !schedule.SavesData() {
		t.Fatal(schedule, err)
	}
	// Skipped is said without a concern while the limit has not passed.
	for _, c := range []struct {
		result        webhooks.TriggerResult
		shown, metric string
	}{
		{webhooks.TriggerResult{Status: "rejected", Reason: webhooks.ReasonNothingRunning}, "Skipped", "skipped"},
		{webhooks.TriggerResult{Status: "completed", Outcome: "failure", Reason: "execution_failed"}, "Saving failed. See History.", "failed"},
		{webhooks.TriggerResult{Status: "rejected", Reason: "variables_changed_since_deploy"}, "variables changed", "did_not_run"},
		{webhooks.TriggerResult{Status: "completed", Outcome: "success"}, "Saved", "succeeded"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		d.result, d.ran = c.result, cancel
		stopped := make(chan error, 1)
		go func() { stopped <- svc.RunTriggers(ctx, d) }()
		r.post(tab+"/run", nil)
		for running := true; running; {
			select {
			case err := <-stopped:
				testutil.OK(t, err)
				running = false
			case <-time.After(20 * time.Millisecond):
				// A worker may drop what was queued before it started.
				if last, err := svc.LastBackup(context.Background(), schedule.ID); ctx.Err() == nil && err == nil && (last == nil || last.Status != "accepted" && last.Status != "running") {
					r.post(tab+"/run", nil)
				}
			}
		}
		cancel()
		page := r.do("GET", tab, r.session, nil).Body.String()
		hasAll(t, c.metric, page, c.shown, "Stack data weekly on Sunday at 03:00 (UTC)", "Restore saved data from")
		// A skip raises nothing yet, so its reason stands beside it.
		if strings.Contains(page, "data-backup-reason") != (c.metric == "skipped") {
			t.Fatalf("%s: %s", c.metric, page)
		}
		if c.metric == "succeeded" {
			hasAll(t, "saved", page, "data-backup-unproven", `No restore has been tested. Restore from <a href="/stacks/synthetic/web?tab=history">History</a>.`)
		}
		hasAll(t, c.metric, r.scrape(), `brine_stack_last_backup_info{host="local",stack="web",result="`+c.metric+`"} 1`)
	}
}

// A skipped run is no concern until the last backup is older than the limit.
func TestSkippedSaveIsLateInTheEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	at := func(age time.Duration, status webhooks.RequestStatus, reason string) *webhooks.IncomingRequest {
		return &webhooks.IncomingRequest{Status: status, Outcome: "success", Reason: reason, CreatedAt: now.Add(-age)}
	}
	skipped := at(time.Hour, "rejected", webhooks.ReasonNothingRunning)
	for name, c := range map[string]struct {
		success *webhooks.IncomingRequest
		created time.Duration
		kind    string
	}{
		"new":         {nil, time.Hour, ""},
		"never saved": {nil, 48 * time.Hour, "No backup recorded"},
		"fresh":       {at(2*time.Hour, "completed", ""), 90 * time.Hour, ""},
		"late":        {at(40*time.Hour, "completed", ""), 90 * time.Hour, "Backup overdue"},
	} {
		b := stackBackup{Stack: "web", Last: skipped, Success: c.success,
			Schedule: webhooks.Trigger{Enabled: true, Action: webhooks.ActionBackup, MaxAgeHours: 36, CreatedAt: now.Add(-c.created)}}
		got := ""
		if f, ok := findings.StackBackupFinding(b, now); ok {
			got = f.Word
		}
		if got != c.kind {
			t.Errorf("%s: %q, want %q", name, got, c.kind)
		}
	}
}

// A save's own plan lists no images, so the login its snapshot commands may
// need comes from the images of the deploy. A save is never the running version.
func TestSaveCarriesTheSavedLogin(t *testing.T) {
	t.Parallel()
	r, deployed := saveRig(t)
	store := registrylogin.Open(t.TempDir())
	login, err := registrylogin.New("registry.example.com", "reader", "saved-password", true, nil)
	testutil.OK(t, err)
	testutil.OK(t, store.Save(login))
	r.svc.Login = store.For
	got, err := r.save()
	if err != nil || !got.Sent {
		t.Fatal(err)
	}
	if sent := r.host.Applied.GetLogins(); len(sent) != 1 || sent[0].GetRegistry() != "registry.example.com" {
		t.Fatalf("%d logins sent", len(sent))
	}
	records, err := r.svc.Store.List("web")
	testutil.OK(t, err)
	if now := hostdeploy.RunningNow(records); now == nil || now.RequestID != deployed.RequestID || hostdeploy.Unsettled(records) {
		t.Fatalf("running: %+v", now)
	}
}

// update applies a changed source over saveRig's deploy, ending as given, and
// has the host answer as before afterwards.
func (r *deployRig) update(t *testing.T, outcome hostdeploy.Outcome, state string) *hostdeploy.Record {
	t.Helper()
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", "amends \"x\"\n// newer\n"))
	r.host.Outcome, r.host.Resources = outcome, nil
	if state != "" {
		r.host.Resources = []*agentapi.ResourceResult{result("container", "web-app", state)}
	}
	rec := r.apply(t, r.plan(nil))
	r.host.Outcome, r.host.Resources = "", nil
	r.acknowledge(t, rec)
	return rec
}

// acknowledge resolves a request of unknown outcome, which until then refuses
// every other.
func (r *deployRig) acknowledge(t *testing.T, rec *hostdeploy.Record) {
	t.Helper()
	if rec.Outcome != hostdeploy.OutcomeUnknown {
		return
	}
	if got, err := r.save(); err == nil || got.Sent {
		t.Fatal("saved over an unresolved request", err)
	}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "unknown", Acknowledged: true}}}
	_, err := r.svc.Acknowledge(context.Background(), "web", rec.RequestID)
	testutil.OK(t, err)
}

// A deploy that certainly left the containers as they were is passed over: a
// save runs the files of the one before it, which still runs.
func TestSaveAfterADeployThatDidNotSucceed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcome hostdeploy.Outcome
		state   string // of the container it was to replace
		saves   bool
	}{
		"rolled back":             {hostdeploy.OutcomeFailed, "restored", true},
		"nothing attempted":       {hostdeploy.OutcomeFailed, "not_attempted", true},
		"declined":                {hostdeploy.OutcomeDeclined, "", true},
		"failed, not rolled back": {hostdeploy.OutcomeFailed, "failed", false},
		"failed, nothing said":    {hostdeploy.OutcomeFailed, "", false},
		"unknown":                 {hostdeploy.OutcomeUnknown, "unknown", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, deployed := saveRig(t)
			r.update(t, c.outcome, c.state)
			applies := r.host.Applies
			got, err := r.save()
			if !c.saves {
				if !errors.Is(err, hostdeploy.ErrSaveDeployFailed) || got.Sent || r.host.Applies != applies {
					t.Fatalf("%v sent=%v", err, got.Sent)
				}
				return
			}
			if err != nil || !got.Sent || got.Record.Base != deployed.RequestID || got.Record.ArchiveDigest != deployed.ArchiveDigest {
				t.Fatalf("%v %+v", err, got.Record)
			}
		})
	}
}

// Where approval is required, what counts is the approval of the deploy that
// runs, not of the one that was rolled back.
func TestSaveAfterARollbackGoesByTheEarlierApproval(t *testing.T) {
	t.Parallel()
	for name, approved := range map[string]bool{"earlier approved": true, "earlier not approved": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, deployed := saveRig(t)
			newer := r.update(t, hostdeploy.OutcomeFailed, "restored")
			testutil.OK(t, r.store.SetApproval("web", true, "local"))
			for i, rec := range []*hostdeploy.Record{deployed, newer} {
				at := rec.SentAt.Add(time.Duration(i+1) * time.Hour)
				rec.SentAt = &at
				// Only one of the two was approved.
				if approved == (i == 0) {
					rec.ApprovedBy = "sso:alice"
				}
				testutil.OK(t, r.svc.Store.Save(rec))
			}
			applies := r.host.Applies
			got, err := r.save()
			switch {
			case approved && (err != nil || !got.Sent || got.Record.Base != deployed.RequestID):
				t.Fatalf("%v %+v", err, got.Record)
			case !approved && (!errors.Is(err, hostdeploy.ErrBackupWaits) || got.Sent || r.host.Applies != applies):
				t.Fatalf("%v sent=%v", err, got.Sent)
			}
		})
	}
}

// act sends a reviewed request that is not a deploy.
func (r *deployRig) act(t *testing.T, form url.Values) *hostdeploy.Record {
	t.Helper()
	id := requestID(t, r.plan(form))
	if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	rec, err := r.svc.Store.Load("web", id)
	if err != nil || rec.SentAt == nil {
		t.Fatal("not sent", err)
	}
	return rec
}

// A down or teardown leaves no other version running: with no container left a
// save is skipped, and what one left running is still of the deploy.
func TestSaveAfterADownOrTeardown(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"down", "teardown"} {
		for _, left := range []bool{false, true} {
			t.Run(action+map[bool]string{false: "", true: ", partly"}[left], func(t *testing.T) {
				t.Parallel()
				r, deployed := saveRig(t)
				running := r.host.Existing
				if left {
					r.host.Outcome, r.host.Resources = hostdeploy.OutcomeFailed, []*agentapi.ResourceResult{result("container", "web-db", "done")}
				}
				r.act(t, url.Values{"action": {action}})
				r.host.Outcome, r.host.Resources, r.host.Existing = "", nil, nil
				if left {
					r.host.Existing = running
				}
				applies := r.host.Applies
				got, err := r.save()
				switch {
				case left && (err != nil || !got.Sent || got.Record.Base != deployed.RequestID):
					t.Fatalf("%v %+v", err, got.Record)
				case !left && (!errors.Is(err, hostdeploy.ErrNothingRunning) || got.Sent || r.host.Applies != applies):
					t.Fatalf("%v sent=%v", err, got.Sent)
				}
			})
		}
	}
}

// After a recover that may have changed the containers, which deploy they are of
// is not known.
func TestSaveAfterARecover(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcome hostdeploy.Outcome
		state   string
		saves   bool
	}{
		"succeeded":         {hostdeploy.OutcomeSucceeded, "done", false},
		"failed part way":   {hostdeploy.OutcomeFailed, "done", false},
		"unknown":           {hostdeploy.OutcomeUnknown, "unknown", false},
		"declined":          {hostdeploy.OutcomeDeclined, "", true},
		"nothing attempted": {hostdeploy.OutcomeFailed, "not_attempted", true},
	} {
		for _, choice := range []string{"previous", "current"} {
			t.Run(name+", "+choice, func(t *testing.T) {
				t.Parallel()
				r, deployed := saveRig(t)
				r.host.Outcome = c.outcome
				if c.state != "" {
					r.host.Resources = []*agentapi.ResourceResult{result("container", "web-app", c.state)}
				}
				recovered := r.act(t, url.Values{"action": {"recover"}, "recover": {choice}})
				r.host.Outcome, r.host.Resources = "", nil
				r.acknowledge(t, recovered)
				applies := r.host.Applies
				got, err := r.save()
				switch {
				case c.saves && (err != nil || !got.Sent || got.Record.Base != deployed.RequestID):
					t.Fatalf("%v %+v", err, got.Record)
				case !c.saves && (!errors.Is(err, hostdeploy.ErrSaveRecovered) || got.Sent || r.host.Applies != applies):
					t.Fatalf("%v sent=%v", err, got.Sent)
				}
				// The next deploy settles it.
				if !c.saves && c.outcome == hostdeploy.OutcomeSucceeded {
					again := r.apply(t, r.plan(nil))
					r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: again.SnapshotID, Stack: "web", Digest: again.ArchiveDigest}}
					if got, err := r.save(); err != nil || got.Record.Base != again.RequestID {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

// scheduling gives the rig a stack's backup schedules.
func scheduling(t *testing.T, r *deployRig) *webhooks.Service {
	t.Helper()
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	testutil.OK(t, err)
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	return svc
}

// oldSchedule saves a backup schedule of the stack "web" as an earlier release's
// tab did, of its data where job is "".
func oldSchedule(t *testing.T, r *deployRig, svc *webhooks.Service, job string) {
	t.Helper()
	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	_, _, err = svc.SaveTrigger(context.Background(), webhooks.Trigger{Name: "Backup of web", StackID: webhooks.StackID("web", stack.CreatedAt),
		TargetID: "local_fixture", Action: webhooks.ActionBackup, Enabled: true, Job: job, MaxAgeHours: 36,
		Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}})
	testutil.OK(t, err)
}

const (
	backupsTab  = "/web/stacks/local/web/backups"
	chooseData  = `id="backup-of-data"`
	dataChosen  = `id="backup-of-data" name="of" value="data" required checked`
	chooseJob   = `id="backup-of-job"`
	jobChosen   = `id="backup-of-job" name="of" value="job" required checked`
	servicesOff = "services stop while saved"
)

func (r *deployRig) backups() string {
	return r.do("GET", backupsTab, r.session, nil).Body.String()
}

// A snapshot block that nobody deployed offers nothing to save.
func TestStackDataNotDeployed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc := scheduling(t, r)
	recipe := backupRecipe(t, r)
	const first = "Stack data: deploy the stack first."

	recipe.Snapshot(t, false)
	hasAll(t, "no schedule", r.backups(), "data-backup-nothing", "/backups/daily/#write-the-job", "/backups/data/#add-it-to-a-service")
	lacks(t, r.backups(), first, "Save schedule", "data-backup-form")

	oldSchedule(t, r, svc, "backup")
	page := r.backups()
	hasAll(t, "blocks only in the file", page, first)
	lacks(t, page, chooseData, "data-backup-nothing", "Save schedule")

	recipe.Snapshot(t, false, "backup")
	page = r.backups()
	hasAll(t, "blocks only in the file, and a job", page, first, jobChosen, "Save schedule", `<div class="ui-field-row" data-backup-job-row="">`)
	lacks(t, page, chooseData)

	recipe.Jobs(t)
	page = r.backups()
	hasAll(t, "neither", page, "data-backup-moved", "backups/remove")
	lacks(t, page, "Stack data:", "Save schedule")
}

// The stack's data is offered by what the deploy's record lists, and what is not
// known of that is said.
func TestStackDataChoice(t *testing.T) {
	t.Parallel()
	r, _ := saveRig(t)
	svc := scheduling(t, r)
	recipe := backupRecipe(t, r)
	oldSchedule(t, r, svc, "")

	recipe.Snapshot(t, false)
	page := r.backups()
	hasAll(t, "deployed", page, dataChosen, servicesOff, "Save schedule", `value="36" data-daily="36" data-weekly="180" data-follows`, "Restore saved data from")
	lacks(t, page, chooseJob, `id="backup-job"`, "data-backup-data-note", "data-backup-nothing")
	// Every block saves while running, as long as the file is what was deployed.
	recipe.Snapshot(t, true)
	lacks(t, r.backups(), servicesOff)
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", "amends \"x\"\n// never deployed\n"))
	hasAll(t, "the file changed", r.backups(), dataChosen, servicesOff)

	recipe.Snapshot(t, false, "backup")
	hasAll(t, "both", r.backups(), dataChosen, chooseJob, `data-backup-job-row="" hidden=""`, `name="job" required disabled`)

	form := func(of, job, day, at, age string) url.Values {
		return url.Values{"of": {of}, "job": {job}, "day": {day}, "at": {at}, "zone": {"Europe/London"}, "max_age_hours": {age}}
	}
	w := r.post(backupsTab, form("data", "", "fri", "3am", "99"))
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	hasAll(t, "a refused save keeps what was typed", w.Body.String(), dataChosen, `<option value="fri" selected>Friday</option>`, `value="99" data-daily="36" data-weekly="180">`)

	w = r.post(backupsTab, form("data", "", "mon", "03:00", "180"))
	hasAll(t, "weekly", w.Body.String(), "Schedule saved.", "Stack data weekly on Monday at 03:00 (Europe/London)", dataChosen,
		`<option value="mon" selected>Monday</option>`, `value="180" data-daily="36" data-weekly="180" data-follows`)
	w = r.post(backupsTab, form("data", "", "", "03:00", "48"))
	hasAll(t, "daily", w.Body.String(), "Stack data daily at 03:00 (Europe/London)", `value="48" data-daily="36" data-weekly="180">`)

	// A job stays one, although the data could be chosen.
	w = r.post(backupsTab, form("job", "backup", "tue", "03:00", "180"))
	hasAll(t, "a job", w.Body.String(), `<span class="stack-mono stack-break">backup</span> weekly on Tuesday at 03:00`, jobChosen, chooseData, "Find the backup where the job wrote it.")
	lacks(t, w.Body.String(), dataChosen, "Restore saved data from")

	// What is deployed is not known after a deploy that failed part way.
	r.post(backupsTab, form("data", "", "", "03:00", "36"))
	r.update(t, hostdeploy.OutcomeFailed, "failed")
	const failed = "Stack data: not known, the last deploy did not succeed."
	hasAll(t, "failed, data scheduled", r.backups(), failed, dataChosen)
	r.post(backupsTab+"/remove", nil)
	lacks(t, r.backups(), failed, "data-backup-form", "Save schedule")
	oldSchedule(t, r, svc, "backup")
	hasAll(t, "failed, a job scheduled", r.backups(), failed, jobChosen)
	lacks(t, r.backups(), chooseData)
	recipe.Jobs(t)
	page = r.backups()
	hasAll(t, "failed, nothing to choose", page, failed)
	lacks(t, page, "data-backup-nothing", "Save schedule")

	// Nor where the deploy's record cannot say.
	recipe.Snapshot(t, false)
	deployed := r.apply(t, r.plan(nil))
	r.post(backupsTab+"/remove", nil)
	oldSchedule(t, r, svc, "")
	hasAll(t, "deployed again", r.backups(), dataChosen)
	r.post(backupsTab+"/remove", nil)
	oldSchedule(t, r, svc, "backup")
	deployed.Plan = []byte("{}")
	testutil.OK(t, r.svc.Store.Save(deployed))
	page = r.backups()
	hasAll(t, "unreadable", page, "Stack data: not known, the deploy records cannot be read.")
	lacks(t, page, chooseData, "data-backup-nothing")
}
