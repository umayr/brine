package deploys

// What Brine last read of the runs of each stack's jobs, for what needs
// attention. Nothing polls for it: a stack's host is asked as its containers are
// judged, and only after something that may have changed a run.

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// runsEvery is how often one stack's runs are read at most.
const runsEvery = time.Minute

// StackRuns is what is known of the runs of one stack's jobs.
type StackRuns struct {
	// Jobs are those of the host's last answer. Answered is false before the
	// first, which is not a stack without jobs.
	Jobs     []host.JobStatus
	Answered bool
	// Current is set when that answer is of the containers and requests as they
	// are now, and Failed when the newest read failed.
	Current, Failed bool
	// Others are the job containers that the answer says are of no run: those of
	// `dill job`, hooks, checks and the backup's old action. One that was not
	// there to be asked about is not among them.
	Others map[string]bool
	// NotStarted is NotStartedAgain.
	NotStarted map[string]string
	// Overdue are the jobs that missed a time of their schedule, and are not
	// known to have succeeded since.
	Overdue map[string]Overdue
	// Unsaved are the services whose data a time of their schedule missed to
	// save, and that have not been saved since.
	Unsaved map[string]Overdue
	// SavesScheduled is set while a save of the stack's data has a schedule that
	// is not paused, as the host last listed it, or whether one has cannot be
	// told.
	SavesScheduled bool
	// JobScheduled is the same of the stack's backup job, store.Stack.BackupJob:
	// the last deploy gave it a schedule that is not paused, or whether it did
	// cannot be told.
	JobScheduled bool
}

// SeenJob is the job of that name as its host last listed it, or nil. No host is
// asked.
func (s *Service) SeenJob(stack *store.Stack, name string) *host.JobStatus {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	e := s.seen.stacks[stack.ID]
	if e == nil || e.host != cmp.Or(stack.Host, hostdeploy.LocalHost) || !e.born.Equal(stack.CreatedAt) {
		return nil
	}
	if job := (StackRuns{Jobs: e.jobs}).Job(name); job != nil {
		out := *job
		return &out
	}
	return nil
}

// Job is the job of that name, or nil.
func (r StackRuns) Job(name string) *host.JobStatus {
	i := slices.IndexFunc(r.Jobs, func(j host.JobStatus) bool { return j.Name == name })
	if i < 0 {
		return nil
	}
	return &r.Jobs[i]
}

// AwaitsStart reports whether a deploy stopped the job's run and nothing has
// started it since.
func AwaitsStart(j *host.JobStatus) bool {
	return j != nil && !j.Removed && j.Current == nil && j.Last != nil && j.Last.ReplacementDue && j.Last.Replacement == ""
}

type seenRuns struct {
	mu     sync.Mutex
	stacks map[store.StackID]*runsOf
	going  sync.WaitGroup
	// every is runsEvery, which tests stand in for.
	every time.Duration
}

type runsOf struct {
	host string
	born time.Time // when the stack was made: another may have its ID later
	// none is a stack without jobs, which is not asked about.
	none bool
	// containers are the job containers of the last reading, by ID.
	containers map[string]seenContainer
	// changes counts what may have changed a run, and covered is the count that
	// the last answer was asked after.
	changes, covered          uint64
	reading, failed, answered bool
	tried                     time.Time
	jobs                      []host.JobStatus
	// runs are the containers known to be a run's, and others those of none.
	runs, others map[string]bool
}

type seenContainer struct{ job, state string }

// JobRunsSeen is what is known of the runs of each of stacks that has jobs, or
// may have. containers are those of each host that has a current reading. It
// waits for no host: what has to be read is read beside, for the next time.
func (s *Service) JobRunsSeen(stacks []*store.Stack, containers map[string][]engine.ContainerInfo) map[store.StackID]StackRuns {
	out := map[store.StackID]StackRuns{}
	for _, stack := range stacks {
		runs, ok := s.jobRunsSeen(stack, containers)
		runs.Overdue = s.overdueJobs(stack)
		maps.DeleteFunc(runs.Overdue, func(name string, o Overdue) bool {
			job := runs.Job(name)
			return job != nil && job.Succeeded.After(o.At)
		})
		runs.Unsaved, runs.SavesScheduled = s.overdueSaves(stack), s.savesBySchedule(stack)
		runs.JobScheduled = s.backupJobScheduled(stack)
		// A stack without jobs that is here for its saves has no runs to be read.
		if !ok && len(runs.Overdue) == 0 {
			runs.Answered, runs.Current = true, true
		}
		if ok || len(runs.Overdue)+len(runs.Unsaved) > 0 || runs.SavesScheduled || runs.JobScheduled {
			runs.NotStarted = s.NotStartedAgain(stack.ID)
			out[stack.ID] = runs
		}
	}
	return out
}

func (s *Service) jobRunsSeen(stack *store.Stack, containers map[string][]engine.ContainerInfo) (StackRuns, bool) {
	on := cmp.Or(stack.Host, hostdeploy.LocalHost)
	// Reads work wherever there is a host to ask, deploys on it or not.
	client, unreachable := s.Client(on)
	list, read := containers[on]
	own := map[string]seenContainer{}
	for _, c := range list {
		if c.Labels["dill.job-stack"] == stack.Name && c.Labels["dill.job-name"] != "" {
			own[c.ID] = seenContainer{c.Labels["dill.job-name"], c.State}
		}
	}

	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	e := s.seen.stacks[stack.ID]
	if e != nil && (e.host != on || !e.born.Equal(stack.CreatedAt)) {
		e = nil
	}
	if e == nil || e.none && len(own) > 0 {
		if len(own) == 0 {
			if names, err := s.Requests.DeployedJobsSince(stack.ID, stack.CreatedAt, on); err == nil && len(names) == 0 {
				s.seen.stacks[stack.ID] = &runsOf{host: on, born: stack.CreatedAt, none: true}
				return StackRuns{}, false
			}
		}
		e = &runsOf{host: on, born: stack.CreatedAt, changes: 1}
		s.seen.stacks[stack.ID] = e
	}
	if e.none {
		return StackRuns{}, false
	}
	// Without a host to ask, containers that no deploy of Brine's made are all
	// there is to go by.
	if unreachable != nil && !e.answered {
		if names, err := s.Requests.DeployedJobsSince(stack.ID, stack.CreatedAt, on); err == nil && len(names) == 0 {
			return StackRuns{}, false
		}
	}
	if read && !maps.Equal(own, e.containers) {
		e.containers = own
		e.changes++
	}
	unended := slices.ContainsFunc(e.jobs, func(j host.JobStatus) bool { return j.Current != nil })
	if !e.reading && (e.changes != e.covered || e.failed || unended) && s.now().Sub(e.tried) >= s.seen.every {
		e.tried = s.now()
		// A host that is not there is not asked.
		if unreachable != nil {
			e.failed = true
		} else {
			e.reading = true
			name, changes, seen, runs := stack.Name, e.changes, e.containers, e.runs
			s.seen.going.Go(func() { s.readRuns(client, name, e, changes, seen, runs) })
		}
	}
	return StackRuns{Jobs: e.jobs, Answered: e.answered, Current: e.answered && unreachable == nil && !e.failed && e.changes == e.covered,
		Failed: e.failed, Others: e.others}, true
}

// readRuns asks the host once for the stack's jobs, and for the runs of a job
// only where a container is of neither run the list names.
func (s *Service) readRuns(client agentapi.HostServiceClient, stack string, e *runsOf, changes uint64, seen map[string]seenContainer, known map[string]bool) {
	ctx := context.Background() // each call has its own timeout
	list, err := listJobs(ctx, client, stack)
	runs := map[string]bool{}
	for container := range seen {
		if known[container] {
			runs[container] = true
		}
	}
	named := func(run *host.JobRunRecord) {
		if run != nil && run.Container != "" {
			runs[run.Container] = true
		}
	}
	for _, job := range list.Jobs {
		named(job.Current)
		named(job.Last)
	}
	for _, job := range list.Jobs {
		unnamed := func() bool {
			for container, c := range seen {
				if c.job == job.Name && !runs[container] {
					return true
				}
			}
			return false
		}
		if err != nil || job.Current == nil && job.Last == nil || !unnamed() {
			continue
		}
		var of []host.JobRunRecord
		if of, err = listRuns(ctx, client, stack, job.Name); err == nil {
			for i := range of {
				named(&of[i])
			}
		}
	}

	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	e.reading, e.failed = false, err != nil
	if err != nil {
		return
	}
	others := map[string]bool{}
	for container := range seen {
		if !runs[container] {
			others[container] = true
		}
	}
	e.jobs, e.runs, e.others, e.answered, e.covered = list.Jobs, runs, others, true, changes
}

// runsChanged notes a request of the stack that ended: it may have started a
// run, or changed which jobs there are.
func (s *Service) runsChanged(id store.StackID) {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	switch e := s.seen.stacks[id]; {
	case e == nil:
	case e.none:
		delete(s.seen.stacks, id)
	default:
		e.changes++
	}
}

// SetRunsEvery is how often one stack's runs are read at most, for tests.
func (s *Service) SetRunsEvery(every time.Duration) {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	s.seen.every = every
}

// WaitForJobRuns returns once no read of runs is under way.
func (s *Service) WaitForJobRuns() { s.seen.going.Wait() }
