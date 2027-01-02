package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

const chooseBackup = backupsTab + "/job"

// backupRecipeRig is saveRig whose deployed stack has the jobs "backup" and "prune",
// the first with a schedule and the second too where both, and a snapshot block
// with a schedule where save.
func backupRecipeRig(t *testing.T, save, both bool) *deployRig {
	t.Helper()
	r, _ := saveRig(t)
	r.host.Images[0].Jobs = []string{"backup", "prune"}
	r.apply(t, r.plan(nil))
	at := func(clock string) *agentapi.JobSchedule { return &agentapi.JobSchedule{At: clock, Zone: "UTC"} }
	r.handler.Deploys.WaitForJobRuns()
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{
		{Name: "backup", Manual: true, Schedule: at("04:10")}, {Name: "prune", Manual: true}}}
	if both {
		r.host.Jobs.Items[1].Schedule = at("05:00")
	}
	if save {
		r.host.Jobs.Saves = []*agentapi.DeployedSave{{Service: "web", Schedule: at("02:00")}}
	}
	// A resume of what is not paused reads the schedules, and changes nothing.
	testutil.OK(t, r.handler.Deploys.ResumeJob(context.Background(), "web", "backup"))
	return r
}

func (r *deployRig) backupJob(t *testing.T) string {
	t.Helper()
	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	return stack.BackupJob
}

func (r *deployRig) choose(job string) *httptest.ResponseRecorder {
	return r.post(chooseBackup, url.Values{"job": {job}})
}

// Only the owner's browser session chooses the backup job, and only one of the
// last deploy, or none.
func TestChooseBackupJob(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": {"Cookie": r.session["Cookie"]}} {
		if w := r.do("POST", chooseBackup, headers, url.Values{"job": {"backup"}}); w.Code < 400 {
			t.Fatalf("%s: %d", who, w.Code)
		}
	}
	for name, c := range map[string]struct {
		form url.Values
		why  string
	}{
		"no field": {url.Values{}, "Choose a job or None."},
		"unknown":  {url.Values{"job": {"dump"}}, "The stack has no job &#34;dump&#34;."},
	} {
		w := r.post(chooseBackup, c.form)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		hasAll(t, name, w.Body.String(), c.why+" Nothing was saved.")
	}
	if got := r.backupJob(t); got != "" {
		t.Fatal("a refused request saved", got)
	}

	// One without a schedule is offered by its name alone.
	w := r.choose("prune")
	if w.Code != 200 || r.backupJob(t) != "prune" {
		t.Fatalf("unscheduled: %d %s", w.Code, w.Body)
	}
	hasAll(t, "unscheduled", w.Body.String(), `<option value="prune" selected>prune</option>`, "Not scheduled", "data-backup-now")

	w = r.choose("backup")
	if w.Code != 200 || r.backupJob(t) != "backup" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	hasAll(t, "chosen", w.Body.String(), "Saved.", `<option value="backup" selected>backup: daily 04:10</option>`)
	hasAll(t, "API", r.do("GET", "/api/stacks/local/web/backup", hostsBearer(), nil).Body.String(), `"backup_job":"backup"`)
	if w := r.choose(""); w.Code != 200 || r.backupJob(t) != "" {
		t.Fatalf("none: %d %s", w.Code, w.Body)
	}
}

// The tab says what backs the stack up, when it ran and runs next, and why the
// chosen job does not.
func TestBackupsTabOfTheRecipe(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, true, false)
	r.handler.Hidden = hidden.Open(filepath.Join(t.TempDir(), hidden.File))

	// A scheduled save alone is rows of its own, and there is nothing to choose
	// it over but the scheduled job.
	page := r.backups()
	hasAll(t, "save", page, `data-backup-line="web"`, "Not saved yet", "<dt>Next</dt>", "data-backup-now", "Restore saved data from", `<option value="">None</option><option value="backup">backup: daily 04:10</option>`)
	lacks(t, page, "No backup", "data-backup-nothing", "<dt>When</dt>")

	// What reads the jobs meanwhile has to be done with them first.
	r.handler.Deploys.WaitForJobRuns()
	r.host.Jobs.Items[0].Succeeded = timestamppb.New(time.Now().Add(-time.Hour))
	r.choose("backup")
	page = r.backups()
	hasAll(t, "both", page, `data-backup-line="web"`, `data-backup-line="backup"`, "Succeeded", "Next ", "Find the backup where the job wrote it.", "Restore saved data from")

	testutil.OK(t, r.handler.Deploys.PauseSave(context.Background(), "web", "sam", "web"))
	testutil.OK(t, r.handler.Deploys.PauseJob(context.Background(), "web", "sam", "backup"))
	page = r.backups()
	hasAll(t, "paused", page, "Paused", "?tab=jobs", ">No backup<", "data-backup-now")
	testutil.OK(t, r.handler.Deploys.ResumeJob(context.Background(), "web", "backup"))
	lacks(t, r.backups(), ">No backup<")

	// The job loses its schedule, and then leaves the stack. The choice is kept.
	r.handler.Deploys.WaitForJobRuns()
	r.host.Jobs.Items[0].Schedule, r.host.Jobs.Saves = nil, nil
	r.host.Jobs.Items[1].Schedule = &agentapi.JobSchedule{At: "05:00"}
	testutil.OK(t, r.handler.Deploys.ResumeJob(context.Background(), "web", "prune"))
	page = r.backups()
	hasAll(t, "not scheduled", page, "Not scheduled", ">No backup<", `<option value="backup" selected>backup</option>`, "data-backup-now")
	lacks(t, page, "data-backup-line")
	r.handler.Deploys.WaitForJobRuns()
	r.host.Images[0].Jobs = []string{"prune"}
	r.apply(t, r.plan(nil))
	hasAll(t, "gone", r.backups(), "Job gone", ">No backup<")
	// The deploy still has a snapshot block, which Backup saves.
	hasAll(t, "gone", r.backups(), "data-backup-now")
	if got := r.backupJob(t); got != "backup" {
		t.Fatal("the choice was not kept:", got)
	}
}

// Who may not change the choice sees it.
func TestBackupJobIsShownToOthers(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	for chosen, shown := range map[string]string{"": "None", "backup": "backup: daily 04:10"} {
		stack, err := r.handler.Stacks.Get("web")
		testutil.OK(t, err)
		stack.BackupJob = chosen
		w := httptest.NewRecorder()
		r.handler.render(w, "stack-backups", backupPanel{may: may{belowDeployer: true, belowOwner: true}, Ref: "synthetic/web", recipeBackup: r.handler.backups.readRecipeBackup(context.Background(), stack)})
		hasAll(t, "viewer", w.Body.String(), `<dt>Job</dt><dd><span class="stack-mono stack-break">`+shown+`</span>`)
		lacks(t, w.Body.String(), "<select", "<form", "data-backup-now")
	}
}

// Backup runs the chosen job as the Jobs tab does, and without one saves the
// stack's data.
func TestBackUpNowByTheRecipe(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, true, false)
	applied := func(action agentapi.DeployAction) {
		t.Helper()
		// It is answered once sent, so what it comes to is waited for.
		testutil.Eventually(t, "the request to end", func() bool {
			records, err := r.handler.Deploys.Records("web")
			testutil.OK(t, err)
			return !slices.ContainsFunc(records, func(rec *hostdeploy.Record) bool { return rec.State == hostdeploy.StateSending })
		})
		if got := r.host.Applied.GetRequest().GetAction(); got != action {
			t.Fatalf("sent %v, want %v", got, action)
		}
	}
	w := r.post(backupsTab+"/run", nil)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	hasAll(t, "save", w.Body.String(), "Backup started.")
	applied(agentapi.DeployAction_DEPLOY_ACTION_SAVE)
	r.handler.Metrics = true
	hasAll(t, "saved", r.scrape(), `brine_stack_last_backup_info{host="edge",stack="web",result="succeeded"} 1`,
		`brine_stack_last_backup_timestamp_seconds{host="edge",stack="web"} `, `brine_stack_last_backup_success_timestamp_seconds{host="edge",stack="web"} `)

	r.choose("backup")
	if w := r.post(backupsTab+"/run", nil); w.Code != 200 {
		t.Fatalf("job: %d %s", w.Code, w.Body)
	}
	applied(agentapi.DeployAction_DEPLOY_ACTION_JOB_START)
	api := r.do("POST", "/api/stacks/local/web/backup", hostsBearer(), nil)
	if api.Code != http.StatusAccepted {
		t.Fatalf("API: %d %s", api.Code, api.Body)
	}
	hasAll(t, "API", api.Body.String(), `"backup_job":"backup"`)
}

// A choice counts in what is measured, and in the line under the stack's name.
func TestBackupMetricsOfTheRecipe(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	r.handler.Metrics = true
	lacks(t, r.scrape(), "brine_stack_backup_readable{", "brine_stack_last_backup")
	r.choose("backup")
	hasAll(t, "chosen", r.scrape(), `brine_stack_backup_readable{host="edge",stack="web"} 1`)
}

// Saves that only a routine has a schedule for are measured as those of the
// stack's own schedule are. Without a routine they are nobody's backup.
func TestBackupMetricsOfARoutine(t *testing.T) {
	t.Parallel()
	r, _ := saveRig(t)
	r.handler.Metrics = true
	_, err := r.save()
	testutil.OK(t, err)
	lacks(t, r.scrape(), "brine_stack_backup_readable{", "brine_stack_last_backup")

	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	_, err = r.handler.Routines.Save(routines.Routine{Name: "Nightly", Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}, Steps: []routines.Step{{Action: routines.Backup,
		On: []routines.Target{{Stack: stack.ID, Name: stack.Name, Identity: webhooks.StackID(stack.ID, stack.CreatedAt)}}}}})
	testutil.OK(t, err)
	hasAll(t, "routine", r.scrape(), `brine_stack_backup_readable{host="edge",stack="web"} 1`, `brine_stack_last_backup_info{host="edge",stack="web",result="succeeded"} 1`,
		`brine_stack_last_backup_success_timestamp_seconds{host="edge",stack="web"} `)

	broken := filepath.Join(t.TempDir(), "routines.json")
	testutil.OK(t, os.WriteFile(broken, []byte("{"), 0o600))
	r.handler.Routines = routines.Open(broken, nil)
	hasAll(t, "unread", r.scrape(), `brine_stack_backup_readable{host="edge",stack="web"} 0`)
}

// What Brine keeps of the schedules being unreadable says no new No backup, and
// forgets no hidden one.
func TestUnreadSchedulesForgetNoHiddenNoBackup(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	record := hidden.Record{Identity: findings.Identity{Kind: findings.StackNoBackup, Stack: string(stack.ID), Host: hostdeploy.LocalHost}}
	in := attentionInput{Now: time.Now()}
	in.StacksRead, in.DeploysRead, in.ContainersRead = findings.Done, findings.Done, findings.Done
	stack.Host = ""
	in.Stacks = append(in.Stacks, stack)
	in.Containers = append(in.Containers, engine.ContainerInfo{Name: "web-db", Stack: "web", State: "running"})
	if !r.handler.mendedBy(in)(record) {
		t.Fatal("not forgotten where all is read")
	}
	broken := filepath.Join(t.TempDir(), "job-schedules.json")
	testutil.OK(t, os.WriteFile(broken, []byte("{"), 0o600))
	r.remake(t, func(d *deploys.Deps) { d.ScheduleFile = broken })
	if r.handler.mendedBy(in)(record) {
		t.Fatal("forgotten without the schedules")
	}
	testutil.OK(t, r.store.SetBackupJob(stack.ID, "backup"))
	stack.BackupJob = "backup"
	runs := r.handler.Deploys.JobRunsSeen(in.Stacks, nil)
	if !runs[stack.ID].JobScheduled {
		t.Fatal("a choice that cannot be told is said to be no backup")
	}
	hasAll(t, "unread", r.backups(), "Schedule not readable")
	lacks(t, r.backups(), ">No backup<")
	hasAll(t, "choose", r.choose("backup").Body.String(), "The saved schedules cannot be read. Nothing was saved.")
}

// The tab reads its lines again while a run waits or runs, and no longer once it
// ended.
func TestBackupsTabFollowsARun(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	r.choose("backup")
	for state, follows := range map[agentapi.JobRunState]bool{
		agentapi.JobRunState_JOB_RUN_STATE_WAITING:   true,
		agentapi.JobRunState_JOB_RUN_STATE_RUNNING:   true,
		agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED: false,
		agentapi.JobRunState_JOB_RUN_STATE_FAILED:    false,
	} {
		r.handler.Deploys.WaitForJobRuns()
		r.host.Jobs.Items[0].Current = &agentapi.JobRun{Id: "run", Job: "backup", State: state}
		if got := strings.Contains(r.backups(), "data-backup-following"); got != follows {
			t.Errorf("%v: follows %v", state, got)
		}
	}
}

// A routine with a schedule backs a stack up beside what the stack's own
// schedules do: it has a line, and there is no No backup.
func TestBackupsTabOfARoutine(t *testing.T) {
	t.Parallel()
	r := backupRecipeRig(t, false, false)
	r.choose("backup")
	testutil.OK(t, r.handler.Deploys.PauseJob(context.Background(), "web", "sam", "backup"))
	stack, err := r.handler.Stacks.Get("web")
	testutil.OK(t, err)
	nightly := routines.Routine{Name: "Nightly", Steps: []routines.Step{{Action: routines.Backup,
		On: []routines.Target{{Stack: stack.ID, Name: stack.Name, Identity: webhooks.StackID(stack.ID, stack.CreatedAt)}}}}}
	saved, err := r.handler.Routines.Save(nightly)
	testutil.OK(t, err)
	backed := func() bool { return r.handler.home.routineBackups([]*store.Stack{stack})[stack.ID] }
	page := r.backups()
	hasAll(t, "no schedule", page, ">No backup<")
	lacks(t, page, "data-backup-routine")
	if backed() {
		t.Fatal("a routine without a schedule backs it up")
	}

	saved.Schedule = &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	saved, err = r.handler.Routines.Save(saved)
	testutil.OK(t, err)
	page = r.backups()
	hasAll(t, "scheduled", page, `data-backup-routine="`+saved.ID+`"`, `<a href="/routines/`+saved.ID+`">Nightly</a>`, " 03:00", `data-backup-line="backup"`, "Paused", "data-backup-now")
	lacks(t, page, ">No backup<")
	if !backed() {
		t.Fatal("a scheduled routine does not back it up")
	}

	broken := filepath.Join(t.TempDir(), "routines.json")
	testutil.OK(t, os.WriteFile(broken, []byte("{"), 0o600))
	r.handler.Routines = routines.Open(broken, nil)
	page = r.backups()
	hasAll(t, "unread", page, "Saved routines not readable")
	lacks(t, page, ">No backup<", "data-backup-routine")
	if !backed() {
		t.Fatal("unreadable routines say there is no backup")
	}
}
