package web

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

var keptAt = time.Date(2026, 3, 10, 2, 0, 0, 0, time.UTC)

// keptRecord is a request of a schedule that ran the job "copy" at an hour
// after keptAt, with the job's step where it has a state.
func keptRecord(t *testing.T, hour int, outcome hostdeploy.Outcome, step host.StepState, edit ...func(*hostdeploy.Record)) *hostdeploy.Record {
	t.Helper()
	sent := keptAt.Add(time.Duration(hour) * time.Hour)
	request, err := protojson.Marshal(&agentapi.DeployRequest{JobName: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	result := &agentapi.DeployResult{}
	if step != "" {
		s := &agentapi.DeployStep{Kind: "job", Resource: &agentapi.DeployResource{Kind: "job", Name: "copy"}, State: string(step), Start: timestamppb.New(sent.Add(time.Second))}
		if step != host.StepRunning {
			s.End = timestamppb.New(sent.Add(time.Minute))
		}
		if step == host.StepFailed {
			code := int32(3)
			s.Cause, s.ExitCode = string(host.ReasonExited), &code
		}
		result.Steps = []*agentapi.DeployStep{s}
	}
	raw, err := protojson.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	r := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("0", 30) + string([]byte{'0' + byte(hour/10), '0' + byte(hour%10)}),
		Stack: "web", StackID: "web", Host: "h1", Actor: deploys.BackupActor, Action: hostdeploy.ActionJob,
		SentAt: &sent, State: hostdeploy.StateRecorded, Outcome: outcome, Request: request, Result: raw}
	for _, f := range edit {
		f(r)
	}
	return r
}

func TestKeptRunOfARecord(t *testing.T) {
	t.Parallel()
	sending := func(r *hostdeploy.Record) { r.State, r.Result = hostdeploy.StateSending, nil }
	for _, c := range []struct {
		name    string
		record  *hostdeploy.Record
		state   host.JobRunState
		word    string
		started bool
		log     host.JobLogState
		reason  host.Reason
	}{
		{name: "succeeded", record: keptRecord(t, 1, hostdeploy.OutcomeSucceeded, host.StepDone), state: host.JobRunSucceeded, word: "Succeeded", started: true, log: host.JobLogNone},
		{name: "failed", record: keptRecord(t, 1, hostdeploy.OutcomeFailed, host.StepFailed), state: host.JobRunFailed, word: "Failed", started: true, log: host.JobLogKept, reason: host.ReasonExited},
		{name: "declined", record: keptRecord(t, 1, hostdeploy.OutcomeDeclined, "", func(r *hostdeploy.Record) { r.Reason = host.ReasonJobRunning }),
			state: host.JobRunFailed, word: "Did not start", log: host.JobLogNone, reason: host.ReasonJobRunning},
		{name: "no answer yet", record: keptRecord(t, 1, "", "", sending), state: host.JobRunRunning, word: "Running", started: true, log: host.JobLogNone},
		{name: "running", record: keptRecord(t, 1, hostdeploy.OutcomeRunning, host.StepRunning), state: host.JobRunRunning, word: "Running", started: true, log: host.JobLogNone},
		{name: "unknown", record: keptRecord(t, 1, hostdeploy.OutcomeUnknown, host.StepUnknown), state: host.JobRunUnknown, word: "Unknown", started: true, log: host.JobLogNone},
		{name: "cancelled with the job left", record: keptRecord(t, 1, hostdeploy.OutcomeCancelled, host.StepCancelled), state: host.JobRunUnknown, word: "Unknown", started: true, log: host.JobLogNone},
		{name: "fenced", record: keptRecord(t, 1, "", "", sending, func(r *hostdeploy.Record) { r.Fenced = true }), state: host.JobRunFailed, word: "Did not start", log: host.JobLogNone},
	} {
		run := keptRun(c.record, "copy")
		_, word := runMark(run)
		if run.ID != c.record.RequestID || run.Job != "copy" || run.State != c.state || word != c.word || run.Started.IsZero() == c.started || run.Log != c.log || run.Reason != c.reason {
			t.Errorf("%s: %+v %q", c.name, run, word)
		}
		if run.Cause != host.JobRunBySchedule || !run.Asked.Equal(c.record.Sent()) {
			t.Errorf("%s: %s %s", c.name, run.Cause, run.Asked)
		}
	}
	failed := keptRun(keptRecord(t, 1, hostdeploy.OutcomeFailed, host.StepFailed), "copy")
	if failed.ExitCode == nil || *failed.ExitCode != 3 || failed.Length() != 59*time.Second {
		t.Errorf("failed: %+v", failed)
	}
	person := keptRun(keptRecord(t, 1, hostdeploy.OutcomeSucceeded, host.StepDone, func(r *hostdeploy.Record) { r.Actor = "labkeeper" }), "copy")
	if person.Cause != host.JobRunByPerson || startedBy(person) != "labkeeper" {
		t.Errorf("person: %+v", person)
	}
}

func TestKeptRunsBesideTheHosts(t *testing.T) {
	t.Parallel()
	hostRun := func(id string, hour int, state host.JobRunState) host.JobRunRecord {
		at := keptAt.Add(time.Duration(hour) * time.Hour)
		return host.JobRunRecord{ID: id, Job: "copy", State: state, Asked: at, Started: at, Ended: at.Add(time.Second)}
	}
	old := hostRun("h1run", 2, host.JobRunSucceeded)
	for _, c := range []struct {
		name    string
		host    []host.JobRunRecord
		records []*hostdeploy.Record
		ids     []string // of Runs, by their last two characters
		last    host.JobRunState
		current bool
		success time.Duration // of the last success after keptAt
	}{
		{name: "neither"},
		{name: "only records", records: []*hostdeploy.Record{keptRecord(t, 3, hostdeploy.OutcomeSucceeded, host.StepDone), keptRecord(t, 4, hostdeploy.OutcomeFailed, host.StepFailed)},
			ids: []string{"04", "03"}, last: host.JobRunFailed, success: 3*time.Hour + time.Minute},
		{name: "a newer record", host: []host.JobRunRecord{old}, records: []*hostdeploy.Record{keptRecord(t, 3, hostdeploy.OutcomeFailed, host.StepFailed)},
			ids: []string{"03", "un"}, last: host.JobRunFailed, success: 2*time.Hour + time.Second},
		{name: "an older record", host: []host.JobRunRecord{old}, records: []*hostdeploy.Record{keptRecord(t, 1, hostdeploy.OutcomeFailed, host.StepFailed)},
			ids: []string{"un", "01"}, last: host.JobRunSucceeded, success: 2*time.Hour + time.Second},
		{name: "one not final", host: []host.JobRunRecord{old}, records: []*hostdeploy.Record{keptRecord(t, 3, hostdeploy.OutcomeRunning, host.StepRunning)},
			ids: []string{"03", "un"}, last: host.JobRunSucceeded, current: true, success: 2*time.Hour + time.Second},
		{name: "the same run twice", host: []host.JobRunRecord{hostRun(strings.Repeat("0", 31)+"3", 3, host.JobRunSucceeded)},
			records: []*hostdeploy.Record{keptRecord(t, 3, hostdeploy.OutcomeFailed, host.StepFailed)}, ids: []string{"03"}},
		{name: "of another host or action", records: []*hostdeploy.Record{
			keptRecord(t, 1, hostdeploy.OutcomeSucceeded, host.StepDone, func(r *hostdeploy.Record) { r.Host = "h2" }),
			keptRecord(t, 2, hostdeploy.OutcomeSucceeded, host.StepDone, func(r *hostdeploy.Record) { r.Action = hostdeploy.ActionJobStart })}},
	} {
		r := newDeployRig(t)
		if w := r.post("/web/stacks/local/web/host", map[string][]string{"host": {"h1"}}); w.Code != 200 {
			t.Fatalf("set target: %s", w.Body)
		}
		for _, record := range c.records {
			record.CreatedAt = time.Now()
			if err := r.svc.Store.Save(record); err != nil {
				t.Fatal(err)
			}
		}
		st, err := r.store.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		job := StackJob{JobStatus: host.JobStatus{Name: "copy"}}
		if len(c.host) > 0 {
			job.Last, job.Succeeded = &c.host[0], c.host[0].Ended
		}
		kept := withKeptRuns(r.handler, &stackJobsFake{jobs: map[string][]StackJob{"web": {job}}, runs: map[string][]host.JobRunRecord{"copy": c.host}})
		jobs, err := kept.Jobs(t.Context(), st)
		if err != nil {
			t.Fatal(err)
		}
		runs, err := kept.Runs(t.Context(), st, "copy")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, run := range runs {
			ids = append(ids, run.ID[len(run.ID)-2:])
		}
		if !slices.Equal(ids, c.ids) {
			t.Errorf("%s: runs %v, want %v", c.name, ids, c.ids)
		}
		got := jobs[0]
		if c.last != "" && (got.Last == nil || got.Last.State != c.last) {
			t.Errorf("%s: last %+v", c.name, got.Last)
		}
		if (got.Current != nil) != c.current || got.Unstoppable != c.current {
			t.Errorf("%s: current %+v", c.name, got.Current)
		}
		if c.success != 0 && !got.Succeeded.Equal(keptAt.Add(c.success)) {
			t.Errorf("%s: last success %s", c.name, got.Succeeded)
		}
	}
}

// Records that cannot be read are never "No runs", and the output of a failed
// run is the host's, as in History.
func TestKeptRunsInTheTab(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	records := t.TempDir()
	r.svc.Store = hostdeploy.NewStore(records)
	if w := r.post("/web/stacks/local/web/host", map[string][]string{"host": {"h1"}}); w.Code != 200 {
		t.Fatalf("set target: %s", w.Body)
	}
	fake := &stackJobsFake{jobs: map[string][]StackJob{"web": {{JobStatus: host.JobStatus{Name: "copy"}}}}}
	r.handler.StackJobs = withKeptRuns(r.handler, fake)
	const tab = "/web/stacks/local/web/job-tab"
	get := func(path string) string { return r.do("GET", r.onHost(path), r.session, nil).Body.String() }
	save := func(record *hostdeploy.Record) {
		record.CreatedAt = time.Now()
		if err := r.svc.Store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	running := keptRecord(t, 2, hostdeploy.OutcomeRunning, host.StepRunning)
	failed := keptRecord(t, 1, hostdeploy.OutcomeFailed, host.StepFailed)
	save(failed)
	log := tab + "/copy/runs/" + failed.RequestID + "/log"
	r.host.Failed = []*agentapi.FailedOutput{{Resource: &agentapi.DeployResource{Kind: "job", Name: "copy"}, Lines: []string{"reading example.com", "no route"}}}
	if body := get(log); !strings.Contains(body, "reading example.com\nno route") {
		t.Errorf("output: %s", body)
	}
	r.host.Failed = nil
	if body := get(log); !strings.Contains(body, "Log unavailable") {
		t.Errorf("output gone: %s", body)
	}
	save(running)
	body := get(tab)
	if !strings.Contains(body, "data-job-busy") || strings.Contains(body, `data-job-act="stop"`) || strings.Contains(body, `data-job-act="run"`) {
		t.Errorf("a schedule that runs: %s", body)
	}
	if w := r.post(tab+"/copy/stop", map[string][]string{"run": {running.RequestID}}); !strings.Contains(w.Body.String(), "cannot be stopped from here") || slices.ContainsFunc(fake.asked, func(a string) bool { return strings.HasPrefix(a, "stop") }) {
		t.Errorf("stop: %s %q", w.Body, fake.asked)
	}

	if err := os.WriteFile(filepath.Join(records, "web", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.jobs["web"][0].Last = nil
	if body := get(tab); !strings.Contains(body, "Runs not readable") || strings.Contains(body, "No runs") {
		t.Errorf("unreadable: %s", body)
	}
	if err := os.RemoveAll(filepath.Join(records, "web")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(records, "web"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if body := get(tab); !strings.Contains(body, `aria-label="Runs not readable"`) || strings.Contains(body, "No runs") {
		t.Errorf("no record readable: %s", body)
	}
	// A host that does not answer is not stood in for.
	fake.listErr = ErrJobsNoAnswer
	if body := get(tab); !strings.Contains(body, "Host does not answer") || strings.Contains(body, "data-job=") {
		t.Errorf("silent host: %s", body)
	}
}
