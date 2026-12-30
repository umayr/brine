package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
)

var jobDay = time.Date(2026, 12, 29, 7, 40, 0, 0, time.UTC)

func jobHost(t *testing.T) (*Host, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return &Host{state: openState(t, ctx, dir)}, dir
}

// ended is the n-th run of the job, a minute long, n hours into the day.
func ended(job string, n int, state JobRunState) JobRunRecord {
	at := jobDay.Add(time.Duration(n) * time.Hour)
	return JobRunRecord{ID: fmt.Sprintf("%s-%d", job, n), Job: job, Cause: JobRunBySchedule, State: state,
		Asked: at, Started: at, Ended: at.Add(time.Minute), Log: JobLogKept}
}

func put(t *testing.T, h *Host, runs ...JobRunRecord) {
	t.Helper()
	for _, run := range runs {
		if err := h.changeJobs(t.Context(), "engine", "shop", func(f *jobFile) error { return f.put(run) }); err != nil {
			t.Fatal(run.ID, err)
		}
	}
}

func notesOf(t *testing.T, h *Host, job string) *jobNotes {
	t.Helper()
	file, err := h.readJobs("engine", "shop")
	if err != nil {
		t.Fatal(err)
	}
	return file.Jobs[job]
}

func wants(t *testing.T, err error, reason Reason) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != reason {
		t.Fatalf("got %v, want %s", err, reason)
	}
}

func TestJobRunsAreThinnedWithTheirLogs(t *testing.T) {
	t.Parallel()
	h, _ := jobHost(t)
	log := func(run string) bool {
		data, err := h.state.ReadJobLog("engine", "shop", run)
		if err != nil {
			t.Fatal(err)
		}
		return data != nil
	}
	for n := range 30 {
		state := JobRunSucceeded
		if n == 2 || n == 4 {
			state = JobRunFailed
		}
		run := ended("sync", n, state)
		if got := h.keepJobLog("engine", "shop", run.ID, &tailWriter{data: []byte("done\n")}, nil, true); got != JobLogKept {
			t.Fatal(got)
		}
		put(t, h, run)
	}
	put(t, h, ended("other", 1, JobRunSucceeded))
	runs := notesOf(t, h, "sync").Runs
	if len(runs) != keptJobRuns+1 || runs[0].ID != "sync-4" || runs[1].ID != "sync-10" || runs[20].ID != "sync-29" {
		t.Fatalf("kept %d runs from %s", len(runs), runs[0].ID)
	}
	for n := range 30 {
		if kept := n == 4 || n >= 10; log(fmt.Sprintf("sync-%d", n)) != kept {
			t.Errorf("log of run %d: kept is not %v", n, kept)
		}
	}
}

// A job that keeps failing still says when it last worked, and how long it takes.
func TestFailuresDoNotPushOutTheLastSuccess(t *testing.T) {
	t.Parallel()
	h, _ := jobHost(t)
	for n, minutes := range []int{1, 9, 3, 4} {
		run := ended("sync", n, JobRunSucceeded)
		run.Ended = run.Started.Add(time.Duration(minutes) * time.Minute)
		put(t, h, run)
	}
	want := jobDay.Add(3*time.Hour + 4*time.Minute)
	for n := 4; n < 40; n++ {
		put(t, h, ended("sync", n, JobRunFailed))
	}
	got := notesOf(t, h, "sync").status(JobStatus{Name: "sync"})
	if !got.Succeeded.Equal(want) || got.Usual != 210*time.Second || got.Last.ID != "sync-39" || got.Current != nil {
		t.Fatalf("%+v", got)
	}
	if never := (*jobNotes)(nil).status(JobStatus{Name: "new"}); never.Last != nil || !never.Succeeded.IsZero() {
		t.Fatalf("%+v", never)
	}
}

func TestARunIsRecordedOnceAndStaysAsItEnded(t *testing.T) {
	t.Parallel()
	h, _ := jobHost(t)
	run := ended("sync", 1, JobRunRunning)
	run.Ended = time.Time{}
	put(t, h, run)
	add := func(run JobRunRecord) error {
		return h.changeJobs(t.Context(), "engine", "shop", func(f *jobFile) error { return f.put(run) })
	}
	second := ended("sync", 2, JobRunWaiting)
	wants(t, add(second), ReasonJobRunning)
	// The watcher may see the same end twice, before and after it started again.
	put(t, h, ended("sync", 1, JobRunSucceeded), ended("sync", 1, JobRunSucceeded))
	wants(t, add(ended("sync", 1, JobRunFailed)), ReasonInternal)
	wants(t, add(run), ReasonInternal)
	notes := notesOf(t, h, "sync")
	if len(notes.Runs) != 1 || len(notes.Lengths) != 1 || notes.Runs[0].State != JobRunSucceeded {
		t.Fatalf("%+v", notes)
	}
	put(t, h, second)
}

func TestSkippedTimesCountUntilTheNextRunStarts(t *testing.T) {
	t.Parallel()
	h, _ := jobHost(t)
	run := ended("sync", 1, JobRunRunning)
	run.Ended = time.Time{}
	put(t, h, run)
	at := jobDay.Add(5 * time.Hour)
	if err := h.changeJobs(t.Context(), "engine", "shop", func(f *jobFile) error {
		f.skip("sync", at.Add(-time.Hour))
		f.skip("sync", at)
		f.skip("sync", at) // told twice
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put(t, h, ended("sync", 1, JobRunSucceeded))
	if got := notesOf(t, h, "sync"); got.Skipped != 2 || !got.SkippedAt.Equal(at) {
		t.Fatalf("%+v", got)
	}
	next := ended("sync", 6, JobRunWaiting)
	next.Started, next.Ended = time.Time{}, time.Time{}
	put(t, h, next)
	if got := notesOf(t, h, "sync"); got.Skipped != 2 {
		t.Fatal("forgotten before the run started")
	}
	next.State, next.Started = JobRunRunning, next.Asked
	put(t, h, next)
	if got := notesOf(t, h, "sync"); got.Skipped != 0 || !got.SkippedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
}

func TestRecordsOfJobsChangedAtOnceAreAllKept(t *testing.T) {
	t.Parallel()
	h, _ := jobHost(t)
	var wg sync.WaitGroup
	for n := range 12 {
		wg.Go(func() {
			run := ended(fmt.Sprintf("job%d", n), n, JobRunSucceeded)
			if err := h.changeJobs(t.Context(), "engine", "shop", func(f *jobFile) error { return f.put(run) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	file, err := h.readJobs("engine", "shop")
	if err != nil || len(file.Jobs) != 12 {
		t.Fatal(len(file.Jobs), err)
	}
}

// Records that cannot be read are not taken for none, and are not written over.
func TestDamagedJobRecordsAreNotReplaced(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"cut": `{"version":1,"stack":"shop","jobs":{"sync"`, "newer": `{"version":2,"engine":"engine","stack":"shop","jobs":{}}`,
		"another stack": `{"version":1,"engine":"engine","stack":"blog","jobs":{}}`, "no jobs": `{"version":1,"engine":"engine","stack":"shop"}`,
		"another engine":  `{"version":1,"engine":"other","stack":"shop","jobs":{}}`,
		"no notes":        `{"version":1,"engine":"engine","stack":"shop","jobs":{"sync":null}}`,
		"of another job":  `{"version":1,"engine":"engine","stack":"shop","jobs":{"sync":{"runs":[{"id":"a","job":"x"}]}}}`,
		"run without ID":  `{"version":1,"engine":"engine","stack":"shop","jobs":{"sync":{"runs":[{"job":"sync"}]}}}`,
		"empty":           ``,
		"not even object": `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			h, dir := jobHost(t)
			put(t, h, ended("sync", 1, JobRunSucceeded))
			files, err := filepath.Glob(filepath.Join(dir, "jobs-*.json"))
			if err != nil || len(files) != 1 {
				t.Fatal(files, err)
			}
			if err := os.WriteFile(files[0], []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = h.readJobs("engine", "shop")
			wants(t, err, ReasonStateUnavailable)
			wants(t, h.changeJobs(t.Context(), "engine", "shop", func(f *jobFile) error { return f.put(ended("sync", 2, JobRunSucceeded)) }), ReasonStateUnavailable)
			if left, _ := os.ReadFile(files[0]); string(left) != data {
				t.Fatal("the damaged records were written over")
			}
		})
	}
}

func TestJobLogsKeepNoKnownValue(t *testing.T) {
	t.Parallel()
	h, dir := jobHost(t)
	secret := "made-up-value-1234"
	kept := func(wrote *tailWriter, whole bool) (JobLogState, string) {
		state := h.keepJobLog("engine", "shop", "run", wrote, []string{secret}, whole)
		data, err := h.state.ReadJobLog("engine", "shop", "run")
		if err != nil || strings.Contains(string(data), secret) {
			t.Fatal("not safe to keep", err)
		}
		return state, string(data)
	}
	if state, text := kept(&tailWriter{data: []byte("token " + secret + "\n")}, false); state != JobLogUnavailable || text != "" {
		t.Fatal(state, text)
	}
	if state, text := kept(&tailWriter{data: []byte("\x1b[31mtoken " + secret + "\x1b[0m\r\n")}, true); state != JobLogKept || text != "token [redacted]\n" {
		t.Fatalf("%s %q", state, text)
	}
	if state, text := kept(&tailWriter{}, true); state != JobLogKept || text != "\n" {
		t.Fatalf("%s %q", state, text)
	}
	// The cut goes through the value: its rest goes with the line.
	wrote := &tailWriter{limit: 20}
	fmt.Fprintf(wrote, "token %s\nlast line\n", secret)
	if state, text := kept(wrote, true); state != JobLogCut || text != "last line\n" {
		t.Fatalf("%s %q", state, text)
	}
	wrote = &tailWriter{limit: 10}
	fmt.Fprint(wrote, "token "+secret)
	if state, _ := kept(wrote, true); state != JobLogUnavailable {
		t.Fatal(state)
	}
	long := &tailWriter{limit: coordination.MaxJobLog}
	fmt.Fprint(long, strings.Repeat("0123456789abcde\n", coordination.MaxJobLog/8))
	if state, text := kept(long, true); state != JobLogCut || len(text) > coordination.MaxJobLog {
		t.Fatal(state, len(text))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "joblog-*.json"))
	for _, file := range files {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("others can read the log", err)
		}
	}
}

func TestJobRunsAndTheirLogsAreRead(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "engine")
	engineID, err := h.engineNow(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if runs, err := h.JobRuns(t.Context(), "shop", "sync"); err != nil || runs != nil {
		t.Fatal(runs, err)
	}
	for n := range 3 {
		run := ended("sync", n, JobRunSucceeded)
		wrote := &tailWriter{}
		if n > 0 {
			fmt.Fprintf(wrote, "run %d\nended\n", n)
		}
		if run.Log = h.keepJobLog(engineID, "shop", run.ID, wrote, nil, n < 2); n < 2 && run.Log != JobLogKept {
			t.Fatal(run.Log)
		}
		if err := h.changeJobs(t.Context(), engineID, "shop", func(f *jobFile) error { return f.put(run) }); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := h.JobRuns(t.Context(), "shop", "sync")
	if err != nil || len(runs) != 3 || runs[0].ID != "sync-2" || runs[2].ID != "sync-0" {
		t.Fatal(runs, err)
	}
	for n, want := range []string{"", "run 1\nended"} {
		if text, state, err := h.JobLog(t.Context(), "shop", "sync", fmt.Sprintf("sync-%d", n)); err != nil || text != want || state != JobLogKept {
			t.Fatalf("run %d: %q %v", n, text, err)
		}
	}
	// One that was not kept, one of another job or stack, and one that never was.
	for _, of := range [][3]string{{"shop", "sync", "sync-2"}, {"shop", "other", "sync-1"}, {"blog", "sync", "sync-1"}, {"shop", "sync", "../x"}} {
		_, _, err := h.JobLog(t.Context(), of[0], of[1], of[2])
		wants(t, err, ReasonNotFound)
	}
}

// The form on the disk outlives this release: it only gets new fields.
func TestFormOfAJobRunOnTheDisk(t *testing.T) {
	t.Parallel()
	code := 3
	run := JobRunRecord{ID: "a", Job: "sync", Cause: JobRunByPerson, Actor: "me", State: JobRunStopped, Reason: ReasonExited,
		About: &Resource{Kind: JobRun, Name: "n", Service: "s"}, Detail: "d", Deploy: "b", Attempt: 1, Attempts: 2, Asked: jobDay, Started: jobDay,
		Ended: jobDay, ExitCode: &code, Container: "c", WaitsFor: &Resource{Name: "w"}, StoppedBy: "x", StoppedByDeploy: "y", Replacement: "z", Log: JobLogCut}
	data, err := json.Marshal(jobRunEntry{JobRunRecord: run, Needs: []jobNeed{{Container: "app_db", Service: "db", HealthCheck: true, Limit: time.Minute}},
		Timeout: time.Second, SuccessExitCodes: []int{0, 2}, Next: "f"})
	if err != nil {
		t.Fatal(err)
	}
	day := `"2026-12-29T07:40:00Z"`
	want := `{"id":"a","job":"sync","cause":"person","actor":"me","state":"stopped","reason":"exited","about":{"Kind":"` + string(JobRun) + `","Name":"n","Service":"s"},"detail":"d","deploy":"b","attempt":1,"attempts":2,"asked":` + day + `,"started":` + day + `,"ended":` + day + `,"exitCode":3,"container":"c","waitsFor":{"Kind":"","Name":"w","Service":""},"stoppedBy":"x","stoppedByDeploy":"y","replacement":"z","log":"cut","needs":[{"container":"app_db","service":"db","healthCheck":true,"limit":60000000000}],"timeout":1000000000,"successExitCodes":[0,2],"next":"f"}`
	if string(data) != want {
		t.Fatalf("got  %s\nwant %s", data, want)
	}
}
