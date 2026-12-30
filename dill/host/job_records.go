package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
)

const (
	jobFileVersion = 1
	// keptJobRuns is how many ended runs of a job are kept, and as many lengths
	// of its successes. The newest failure stays beside them.
	keptJobRuns = 20
)

// jobFile is what is kept of a stack's jobs on one engine.
type jobFile struct {
	Version int                  `json:"version"`
	Engine  string               `json:"engine"` // by which a watcher finds its files
	Stack   string               `json:"stack"`
	Jobs    map[string]*jobNotes `json:"jobs"`
}

// jobRunEntry is a run as it is kept: its record, and what starting and
// watching it later takes without the recipe. No value of the environment or of
// a secret goes in it.
type jobRunEntry struct {
	JobRunRecord
	Needs            []jobNeed     `json:"needs,omitempty"` // the services to wait for
	Timeout          time.Duration `json:"timeout,omitempty"`
	SuccessExitCodes []int         `json:"successExitCodes,omitempty"` // nil for 0 alone
	Next             string        `json:"next,omitempty"`             // the ID of the run that follows
	// OnDeploy is what the run was started with. Without one it is JobAsk.
	OnDeploy JobOnDeploy `json:"onDeploy,omitempty"`
	jobPending
}

// jobPending is what only a run that has not ended needs.
type jobPending struct {
	// Since is when the run could first have started: its request, the end of the
	// run before it, or that of its last attempt.
	Since time.Time `json:"since,omitzero"`
	// Starting says that the engine was asked to start it, and what came of that
	// is not recorded.
	Starting bool `json:"starting,omitempty"`
	// Retried is StartedAt of the attempt that ended: a container with another
	// one was started since.
	Retried time.Time `json:"retried,omitzero"`
	jobHidden
}

// jobNeed is a service that a job needs ready before it starts.
type jobNeed struct {
	Container   string        `json:"container"`
	Service     string        `json:"service"`
	HealthCheck bool          `json:"healthCheck,omitempty"`
	Limit       time.Duration `json:"limit"` // how long it may take to be ready
}

type jobNotes struct {
	Runs []jobRunEntry `json:"runs"` // oldest first
	// Succeeded is when the job last did, and Lengths how long its last successes
	// ran, oldest first. Runs that fail do not push them out.
	Succeeded time.Time       `json:"succeeded,omitzero"`
	Lengths   []time.Duration `json:"lengths,omitempty"`
	Skipped   int             `json:"skipped,omitempty"`
	SkippedAt time.Time       `json:"skippedAt,omitzero"`
}

func (h *Host) readJobs(engineID, stack string) (*jobFile, error) {
	data, err := h.state.ReadJobs(engineID, stack)
	if err != nil {
		return nil, journalError(err)
	}
	if data == nil {
		return &jobFile{Version: jobFileVersion, Engine: engineID, Stack: stack, Jobs: map[string]*jobNotes{}}, nil
	}
	file := &jobFile{}
	bad := json.Unmarshal(data, file) != nil || file.Version != jobFileVersion || file.Engine != engineID || file.Stack != stack || file.Jobs == nil
	for name, notes := range file.Jobs {
		bad = bad || notes == nil || slices.ContainsFunc(notes.Runs, func(r jobRunEntry) bool { return r.ID == "" || r.Job != name })
	}
	if bad {
		return nil, &Error{Reason: ReasonStateUnavailable, Detail: "the records of the stack's jobs cannot be read"}
	}
	return file, nil
}

// errUnchanged is a change that found nothing to change.
var errUnchanged = errors.New("unchanged")

// changeJobs reads the records, changes them and writes them whole, with nobody
// else between. An error of change leaves them as they were.
func (h *Host) changeJobs(ctx context.Context, engineID, stack string, change func(*jobFile) error) error {
	lock, err := h.state.LockJobs(ctx, engineID, stack)
	if err != nil {
		return journalError(err)
	}
	defer lock.Release()
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return err
	}
	if err := change(file); errors.Is(err, errUnchanged) {
		return nil
	} else if err != nil {
		return err
	}
	// The logs go first: were the records written first and this process then
	// killed, nothing would know of a log that is left.
	for _, run := range file.trim() {
		if err := h.state.RemoveJobLog(engineID, stack, run); err != nil {
			return journalError(err)
		}
	}
	data := marshal(file)
	if data == nil {
		return &Error{Reason: ReasonInternal}
	}
	if err := h.state.WriteJobs(engineID, stack, data); err != nil {
		return journalError(err)
	}
	return nil
}

// put adds the run, or takes the place of the record of the one with its ID. A
// run that ended stays as it ended: only what became of it later is added.
func (f *jobFile) put(run JobRunRecord) error {
	if run.ID == "" || run.Job == "" {
		return &Error{Reason: ReasonInternal}
	}
	run.Detail = cut(strings.Join(strings.Fields(run.Detail), " "), MaxJobDetailBytes)
	notes := f.Jobs[run.Job]
	if notes == nil {
		notes = &jobNotes{}
		f.Jobs[run.Job] = notes
	}
	var before JobRunRecord
	i := slices.IndexFunc(notes.Runs, func(r jobRunEntry) bool { return r.ID == run.ID })
	if i >= 0 {
		before = notes.Runs[i].JobRunRecord
		if before.State.Ended() && before.State != run.State {
			return &Error{Reason: ReasonInternal, Detail: fmt.Sprintf("the run of job %s has ended as %s", run.Job, before.State)}
		}
		notes.Runs[i].JobRunRecord = run
		if run.State.Ended() {
			notes.Runs[i].jobPending = jobPending{}
		}
	} else {
		if notes.current() != nil && !run.State.Ended() {
			return &Error{Reason: ReasonJobRunning}
		}
		notes.Runs = append(notes.Runs, jobRunEntry{JobRunRecord: run})
	}
	if before.Started.IsZero() && !run.Started.IsZero() {
		notes.Skipped, notes.SkippedAt = 0, time.Time{}
	}
	if run.State == JobRunSucceeded && before.State != JobRunSucceeded {
		if run.Ended.After(notes.Succeeded) {
			notes.Succeeded = run.Ended
		}
		if length := run.Length(); length > 0 {
			notes.Lengths = append(notes.Lengths, length)
			notes.Lengths = notes.Lengths[max(0, len(notes.Lengths)-keptJobRuns):]
		}
	}
	return nil
}

// follow brings on the runs that wait for this one, which has ended: the next
// of one that succeeded waits for it no longer, and could start from at on. The
// runs after one that did not succeed end with it, and are returned.
func (f *jobFile) follow(done JobRunRecord, next string, at time.Time) ([]JobRunRecord, error) {
	if done.State == JobRunSucceeded {
		if after := f.run(next); after != nil && after.State == JobRunWaiting {
			after.WaitsFor, after.Since = nil, at
		}
		return nil, nil
	}
	var ended []JobRunRecord
	for after := f.run(next); after != nil && after.State == JobRunWaiting; after = f.run(after.Next) {
		run := after.JobRunRecord
		run.WaitsFor = nil
		if done.State == JobRunStopped {
			run.State, run.StoppedBy, run.StoppedByDeploy = JobRunStopped, done.StoppedBy, done.StoppedByDeploy
		} else {
			run.State, run.Reason, run.About = JobRunFailed, ReasonJobFailed, &Resource{Kind: JobRun, Name: done.Job}
			how := "did not succeed"
			if done.Started.IsZero() {
				how = "was not started"
			}
			run.Detail = fmt.Sprintf("job %s %s", done.Job, how)
		}
		if err := f.put(run); err != nil {
			return nil, err
		}
		ended = append(ended, run)
	}
	return ended, nil
}

// replaced notes that the run with this ID was started in place of those of the
// job whose replacement is due.
func (f *jobFile) replaced(job, id string) {
	if notes := f.Jobs[job]; notes != nil {
		for i := range notes.Runs {
			if run := &notes.Runs[i]; run.ReplacementDue {
				run.Replacement, run.ReplacementDue = id, false
			}
		}
	}
}

// entry is the run of the job with this ID, or nil.
func (f *jobFile) entry(job, id string) *jobRunEntry {
	if notes := f.Jobs[job]; notes != nil {
		if i := slices.IndexFunc(notes.Runs, func(r jobRunEntry) bool { return r.ID == id }); i >= 0 {
			return &notes.Runs[i]
		}
	}
	return nil
}

// run is the run with this ID, of whatever job, or nil.
func (f *jobFile) run(id string) *jobRunEntry {
	for job := range f.Jobs {
		if found := f.entry(job, id); found != nil {
			return found
		}
	}
	return nil
}

// skip notes a time of the job's schedule that was left out as it still ran.
func (f *jobFile) skip(job string, at time.Time) {
	if notes := f.Jobs[job]; notes != nil && at.After(notes.SkippedAt) {
		notes.Skipped++
		notes.SkippedAt = at
	}
}

// trim drops the runs that are no longer kept, and returns their IDs.
func (f *jobFile) trim() []string {
	var dropped []string
	for _, notes := range f.Jobs {
		ended, failed := 0, false
		var kept []jobRunEntry
		for _, run := range slices.Backward(notes.Runs) {
			keep := !run.State.Ended()
			if !keep {
				ended++
				keep = ended <= keptJobRuns || run.State == JobRunFailed && !failed || run.ReplacementDue
				failed = failed || run.State == JobRunFailed
			}
			if keep {
				kept = append(kept, run)
			} else {
				dropped = append(dropped, run.ID)
			}
		}
		slices.Reverse(kept)
		notes.Runs = kept
	}
	return dropped
}

// current is the run that waits or runs, or nil.
func (n *jobNotes) current() *JobRunRecord {
	return n.newest(func(s JobRunState) bool { return !s.Ended() })
}

func (n *jobNotes) newest(is func(JobRunState) bool) *JobRunRecord {
	for _, run := range slices.Backward(n.Runs) {
		if is(run.State) {
			return &run.JobRunRecord
		}
	}
	return nil
}

// status adds what is kept of the job to what its recipe says.
func (n *jobNotes) status(s JobStatus) JobStatus {
	if n == nil {
		return s
	}
	s.Current, s.Last = n.current(), n.newest(JobRunState.Ended)
	s.Succeeded, s.Skipped, s.SkippedAt = n.Succeeded, n.Skipped, n.SkippedAt
	s.Usual = n.usual()
	return s
}

// usual is the median length of the last successes, or 0 without one.
func (n *jobNotes) usual() time.Duration {
	if len(n.Lengths) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(n.Lengths))
	return (sorted[len(sorted)/2] + sorted[(len(sorted)-1)/2]) / 2
}

// JobRuns lists the kept runs of a job on this host's engine, newest first: the
// one that waits or runs, the last 20 that ended, and the newest that failed.
// It changes nothing. A job that never ran has none.
func (h *Host) JobRuns(ctx context.Context, stack, job string) ([]JobRunRecord, error) {
	engineID, err := h.engineNow(ctx)
	if err != nil {
		return nil, err
	}
	file, err := h.readJobs(engineID, stack)
	if err != nil || file.Jobs[job] == nil {
		return nil, err
	}
	var out []JobRunRecord
	for _, run := range slices.Backward(file.Jobs[job].Runs) {
		out = append(out, run.JobRunRecord)
	}
	return out, nil
}

// JobLog is what a kept run wrote, at most its last 256 KB, without the values
// Dill knows, as in every Detail. An app can print others, so it is for those
// who may read the stack's logs. The run's Log says whether there is one:
// without one the error is [ReasonNotFound].
func (h *Host) JobLog(ctx context.Context, stack, job, run string) (string, error) {
	engineID, err := h.engineNow(ctx)
	if err != nil {
		return "", err
	}
	file, err := h.readJobs(engineID, stack)
	if err != nil {
		return "", err
	}
	notes := file.Jobs[job]
	if notes == nil || !slices.ContainsFunc(notes.Runs, func(r jobRunEntry) bool {
		return r.ID == run && (r.Log == JobLogKept || r.Log == JobLogCut)
	}) {
		return "", &Error{Reason: ReasonNotFound}
	}
	data, err := h.state.ReadJobLog(engineID, stack, run)
	if err != nil {
		return "", journalError(err)
	}
	if data == nil {
		return "", &Error{Reason: ReasonNotFound}
	}
	// An empty output is kept as one byte, so that it is not taken for none.
	return strings.TrimSuffix(string(data), "\n"), nil
}

func (h *Host) engineNow(ctx context.Context) (string, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return "", planError(ctx, err, nil)
	}
	defer engine.Close()
	id, err := h.identify(ctx, engine)
	if err != nil {
		return "", planError(ctx, err, nil)
	}
	return id, nil
}

// keepJobLog keeps what a run wrote, before the run is recorded as ended. whole
// says that values are all that Dill knows: without them nothing is kept, since
// one could then not be found in the output.
func (h *Host) keepJobLog(engineID, stack, run string, wrote *tailWriter, values []string, whole bool) JobLogState {
	if !whole {
		return JobLogUnavailable
	}
	text, short := plainText(wrote.data), wrote.cut
	if short {
		// Half a value would not be found: the line that lost its start goes.
		if _, text, whole = strings.Cut(text, "\n"); !whole {
			return JobLogUnavailable
		}
	}
	text = config.Redact(text, values)
	// Values shorter than what stands for them can make it longer.
	if over := len(text) + 1 - coordination.MaxJobLog; over > 0 {
		text, short = strings.ToValidUTF8(text[over:], ""), true
	}
	if h.state.WriteJobLog(engineID, stack, run, []byte(strings.TrimSuffix(text, "\n")+"\n")) != nil {
		return JobLogUnavailable
	}
	if short {
		return JobLogCut
	}
	return JobLogKept
}
