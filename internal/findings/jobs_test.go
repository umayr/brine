package findings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

var runNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func aRun(id string, state host.JobRunState, change ...func(*host.JobRunRecord)) *host.JobRunRecord {
	r := &host.JobRunRecord{ID: id, Job: "migrate", State: state, Asked: runNow.Add(-time.Hour), Started: runNow.Add(-time.Hour), Ended: runNow.Add(-time.Minute), Container: "c-" + id}
	for _, c := range change {
		c(r)
	}
	return r
}

func unstarted(r *host.JobRunRecord) { r.Started, r.Container = time.Time{}, "" }

func due(r *host.JobRunRecord) { r.ReplacementDue, r.StoppedByDeploy = true, "d1" }

func current(jobs ...host.JobStatus) deploys.StackRuns {
	return deploys.StackRuns{Jobs: jobs, Answered: true, Current: true}
}

// jobFacts are facts of the stack "blog" with these runs.
func jobFacts(runs deploys.StackRuns, containers ...engine.ContainerInfo) Facts {
	return Facts{StacksRead: Done, Stacks: []*store.Stack{{ID: "blog", Name: "blog"}}, ContainersRead: Done, Containers: containers,
		JobRuns: map[store.StackID]deploys.StackRuns{"blog": runs}, PendingAfter: time.Hour}
}

func left(id string, exit string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: id, Name: "blog-migrate", State: "exited", Status: "Exited (" + exit + ") 1 minute ago",
		Labels: map[string]string{"dill.job-stack": "blog", "dill.job-name": "migrate"}}
}

func started(id string, at time.Time, action hostdeploy.Action, outcome hostdeploy.Outcome) Deploy {
	return Deploy{Stack: "local/blog", HostName: "box", Record: &hostdeploy.Record{RequestID: id, Stack: "blog", StackID: "blog", Action: action,
		State: hostdeploy.StateRecorded, Request: []byte(`{"jobName":"migrate"}`), Outcome: outcome, Actor: "admin", CreatedAt: at, UpdatedAt: at, SentAt: &at}}
}

// jobSaid is what the facts say of jobs: kind, word and reason.
func jobSaid(f Facts) (out []string) {
	for _, x := range Judge(f, runNow).Findings {
		if x.Subject.Job != "" {
			out = append(out, string(x.Kind)+": "+x.Word+": "+x.Reason)
		}
	}
	return out
}

func TestARunSaysWhatBecameOfItsJob(t *testing.T) {
	t.Parallel()
	code := func(reason host.Reason, exit int) func(*host.JobRunRecord) {
		return func(r *host.JobRunRecord) { r.Reason, r.ExitCode = reason, &exit }
	}
	reason := func(of host.Reason) func(*host.JobRunRecord) {
		return func(r *host.JobRunRecord) { r.Reason = of }
	}
	failed := func(words string) string { return "job_failed: Job failed: " + words }
	for name, test := range map[string]struct {
		run  *host.JobRunRecord
		says string
	}{
		"waiting":         {aRun("r", host.JobRunWaiting, unstarted), ""},
		"running":         {aRun("r", host.JobRunRunning), ""},
		"succeeded":       {aRun("r", host.JobRunSucceeded), ""},
		"stopped":         {aRun("r", host.JobRunStopped, code(host.ReasonExited, 137), func(r *host.JobRunRecord) { r.StoppedBy = "admin" }), ""},
		"stopped by one":  {aRun("r", host.JobRunStopped, code("", 143), due), ""},
		"unknown":         {aRun("r", host.JobRunUnknown), "job_unknown: Job outcome unknown: Outcome unknown"},
		"exited":          {aRun("r", host.JobRunFailed, code(host.ReasonExited, 3)), failed("Exited with 3")},
		"timeout":         {aRun("r", host.JobRunFailed, code(host.ReasonTimeout, 137)), failed("Timed out")},
		"memory":          {aRun("r", host.JobRunFailed, code(host.ReasonOutOfMemory, 137)), failed("Killed, out of memory")},
		"image":           {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonImageUnavailable)), failed("Image not pulled")},
		"secret file":     {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonSecretFileUnavailable)), failed("Secret file not readable")},
		"job needed":      {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonJobFailed)), failed("A job it needs failed")},
		"service needed":  {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonUnhealthy)), failed("A service it needs is unhealthy")},
		"something gone":  {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonCheckFailed)), failed("Something it needs is missing")},
		"engine":          {aRun("r", host.JobRunFailed, unstarted, reason(host.ReasonEngineError)), failed("Engine error")},
		"nothing said":    {aRun("r", host.JobRunFailed), failed("Failed")},
		"a code, no word": {aRun("r", host.JobRunFailed, code("", 2)), failed("Exited with 2")},
	} {
		job := host.JobStatus{Name: "migrate", Last: test.run}
		if !test.run.State.Ended() {
			job = host.JobStatus{Name: "migrate", Current: test.run}
		}
		want := []string{test.says}
		if test.says == "" {
			want = nil
		}
		if got := jobSaid(jobFacts(current(job), left("c-r", "137"))); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestARunsFindingLastsUntilAnotherRuns(t *testing.T) {
	t.Parallel()
	last := aRun("a", host.JobRunFailed)
	for name, test := range map[string]struct {
		now  *host.JobRunRecord
		says int
	}{
		"nothing since":      {nil, 1},
		"one waits":          {aRun("b", host.JobRunWaiting, unstarted), 1},
		"one runs":           {aRun("b", host.JobRunRunning), 0},
		"one waits to retry": {aRun("b", host.JobRunWaiting), 0},
	} {
		if got := jobSaid(jobFacts(current(host.JobStatus{Name: "migrate", Current: test.now, Last: last}))); len(got) != test.says {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A finding leads to the run's container only where that was listed.
func TestARunsFindingNamesTheContainerThatIsThere(t *testing.T) {
	t.Parallel()
	runs := current(host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunFailed)})
	for _, test := range []struct {
		containers []engine.ContainerInfo
		want       string
	}{{nil, ""}, {[]engine.ContainerInfo{left("c-a", "3")}, "c-a"}} {
		found := Judge(jobFacts(runs, test.containers...), runNow).Findings
		if len(found) != 1 || found[0].Subject.Container != test.want || found[0].Run != "a" || found[0].Subject.StackID != "blog" {
			t.Errorf("%+v", found)
		}
	}
}

// The container and the record of a start count only for what has no run.
func TestWhatHasNoRunIsJudgedAsBefore(t *testing.T) {
	t.Parallel()
	ok := host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunSucceeded), Succeeded: runNow.Add(-time.Minute)}
	stopped := host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunStopped)}
	failed := host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunFailed)}
	before, after := runNow.Add(-2*time.Hour), runNow.Add(-time.Second)
	const (
		container = "job_failed: Job failed: Exited (1) 1 minute ago"
		run       = "job_failed: Job failed: Failed"
		command   = "deploy_failed: Job migrate failed"
		start     = "deploy_failed: Start of job migrate failed"
	)
	others := func(r deploys.StackRuns) deploys.StackRuns {
		r.Others = map[string]bool{"own": true}
		return r
	}
	for name, test := range map[string]struct {
		facts Facts
		want  []string // each as far as the reason
	}{
		"a run's container":            {jobFacts(current(stopped), left("c-a", "137")), nil},
		"dill job's container":         {jobFacts(others(current()), left("own", "1")), []string{container}},
		"one not yet asked about":      {jobFacts(current(), left("own", "1")), nil},
		"one beside a waiting run":     {jobFacts(others(current(host.JobStatus{Name: "migrate", Current: aRun("b", host.JobRunWaiting, unstarted)})), left("own", "1")), nil},
		"one beside the run's finding": {jobFacts(others(current(failed)), left("own", "1")), []string{run}},
		"a stack with no runs known":   {func() Facts { f := jobFacts(current(), left("own", "1")); f.JobRuns = nil; return f }(), []string{container}},
		"old action": {func() Facts {
			f := jobFacts(current())
			f.Deploys = []Deploy{started("x", after, hostdeploy.ActionJob, hostdeploy.OutcomeFailed)}
			return f
		}(), []string{command}},
		"old action after a run":      {withRecord(jobFacts(current(failed)), started("x", after, hostdeploy.ActionJob, hostdeploy.OutcomeFailed)), []string{command}},
		"old action before a run":     {withRecord(jobFacts(current(failed)), started("x", before, hostdeploy.ActionJob, hostdeploy.OutcomeFailed)), []string{run}},
		"old action before a success": {withRecord(jobFacts(current(ok)), started("x", before, hostdeploy.ActionJob, hostdeploy.OutcomeFailed)), nil},
		"a refused start":             {withRecord(jobFacts(current(failed)), started("x", after, hostdeploy.ActionJobStart, hostdeploy.OutcomeDeclined)), []string{start}},
		"a start before a success":    {withRecord(jobFacts(current(ok)), started("x", before, hostdeploy.ActionJobStart, hostdeploy.OutcomeFailed)), nil},
		"a start with a stopped run":  {withRecord(jobFacts(current(stopped)), started("a", before, hostdeploy.ActionJobStart, hostdeploy.OutcomeUnknown)), nil},
		"a start with a failed run":   {withRecord(jobFacts(current(failed)), started("a", before, hostdeploy.ActionJobStart, hostdeploy.OutcomeFailed)), []string{run}},
	} {
		got := jobSaid(test.facts)
		for i, said := range got {
			if len(test.want) > i && strings.HasPrefix(said, test.want[i]) {
				got[i] = test.want[i]
			}
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func withRecord(f Facts, d Deploy) Facts {
	f.Deploys = []Deploy{d}
	return f
}

func TestAJobNotStartedAgainIsAFinding(t *testing.T) {
	t.Parallel()
	why := map[string]string{"migrate": "stack_busy"}
	stopped := host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunStopped, due)}
	facts := func(job host.JobStatus, isCurrent bool) Facts {
		runs := current(job)
		runs.NotStarted, runs.Current = why, isCurrent
		return jobFacts(runs, left("c-a", "143"))
	}
	const said = "job_not_started: Job migrate not started again: Stack busy."
	replaced := host.JobStatus{Name: "migrate", Last: aRun("a", host.JobRunStopped, due, func(r *host.JobRunRecord) { r.Replacement = "b" })}
	for name, test := range map[string]struct {
		facts Facts
		want  []string
		run   string
	}{
		"its mark is there":   {facts(stopped, true), []string{said}, "a"},
		"beside the start":    {withRecord(facts(stopped, true), started("s", runNow, hostdeploy.ActionJobStart, hostdeploy.OutcomeFailed)), []string{said}, "a"},
		"it runs":             {facts(host.JobStatus{Name: "migrate", Current: aRun("b", host.JobRunRunning), Last: stopped.Last}, true), nil, ""},
		"it was started":      {facts(replaced, true), nil, ""},
		"the job is gone":     {facts(host.JobStatus{Name: "other"}, true), nil, ""},
		"the host is silent":  {facts(stopped, false), []string{said}, "a"},
		"not yet asked about": {facts(host.JobStatus{Name: "migrate"}, false), []string{said}, ""},
	} {
		if got := jobSaid(test.facts); !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
		for _, f := range Judge(test.facts, runNow).Findings {
			if f.Kind == JobNotStarted && f.Run != test.run {
				t.Errorf("%s: of run %q, want %q", name, f.Run, test.run)
			}
		}
	}
}

// Runs that are not of now leave their host's source not judged.
func TestUnreadRunsAreNotJudged(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		runs         deploys.StackRuns
		says, failed bool
	}{
		"current":    {current(), false, false},
		"not yet":    {deploys.StackRuns{}, true, false},
		"no answer":  {deploys.StackRuns{Failed: true}, true, true},
		"a new fact": {deploys.StackRuns{Answered: true}, true, false},
	} {
		got := Judge(jobFacts(test.runs), runNow).NotJudged
		i := slices.IndexFunc(got, func(n NotJudged) bool { return n.Source == SourceJobRuns })
		if (i >= 0) != test.says || i >= 0 && (got[i].Host != "local" || got[i].Failed != test.failed) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestAFailedRunOfARemovedJobIsPast(t *testing.T) {
	t.Parallel()
	job := host.JobStatus{Name: "migrate", Last: aRun("r", host.JobRunFailed)}
	if said := jobSaid(jobFacts(current(job), left("c-r", "3"))); len(said) != 1 {
		t.Fatalf("while the recipe has it: %q", said)
	}
	job.Removed = true
	if said := jobSaid(jobFacts(current(job), left("c-r", "3"))); len(said) != 0 {
		t.Fatalf("once it has not: %q", said)
	}
}
