package deploys

// What Brine keeps of the schedules of jobs and saves: the moment it first knew each, the
// pauses, and what became of the newest due time. The runs are the host's to
// keep.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// Pause is a schedule that a person paused.
type Pause struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

// scheduledJob is the schedule of one job, or of the save of one service's data. One without a Schedule is only a pause,
// kept for when the job has one again.
type scheduledJob struct {
	Schedule host.JobSchedule `json:"schedule,omitzero"`
	// Zone is the time zone that counted for the schedule when it was noted.
	Zone string `json:"zone,omitempty"`
	// Since is when Brine first knew the schedule, or resumed it: no time before
	// it runs.
	Since  time.Time `json:"since,omitzero"`
	Paused *Pause    `json:"paused,omitempty"`
	// Done is the newest due time that nothing more comes of, and Why why it did
	// not start.
	Done time.Time `json:"done,omitzero"`
	Why  string    `json:"why,omitempty"`
	// Missed is the newest due time that was missed since the last scheduled
	// start, and MissedWhy why.
	Missed    time.Time `json:"missed,omitzero"`
	MissedWhy string    `json:"missed_why,omitempty"`
}

func (j scheduledJob) scheduled() bool { return j.Schedule != (host.JobSchedule{}) }

// changed is j with another schedule or zone, known from now on.
func (j scheduledJob) changed(schedule host.JobSchedule, zone string, now time.Time) scheduledJob {
	return scheduledJob{Schedule: schedule, Zone: zone, Since: now, Paused: j.Paused, Missed: j.Missed, MissedWhy: j.MissedWhy}
}

// scheduledStack are the schedules of one stack's jobs, by job, and of the
// saves of its services' data, by service. A job and a service may have the same
// name, so they are kept apart.
type scheduledStack struct {
	Born  time.Time               `json:"born"`
	Host  string                  `json:"host"`
	Jobs  map[string]scheduledJob `json:"jobs"`
	Saves map[string]scheduledJob `json:"saves,omitempty"`
}

// kind are the schedules of the saves, or of the jobs.
func (e scheduledStack) kind(save bool) map[string]scheduledJob {
	if save {
		return e.Saves
	}
	return e.Jobs
}

func (e *scheduledStack) put(save bool, name string, j scheduledJob) {
	if save && e.Saves == nil {
		e.Saves = map[string]scheduledJob{}
	}
	e.kind(save)[name] = j
}

// of makes e the schedules of stack on host. Those of another stack of the same
// ID are none of its, and of another host only the pauses go along.
func (e *scheduledStack) of(stack *store.Stack, host string) {
	switch {
	case !e.Born.Equal(stack.CreatedAt):
		e.Jobs, e.Saves = nil, nil
	case e.Host != host:
		for _, save := range []bool{false, true} {
			for name, j := range e.kind(save) {
				e.forget(save, name, j)
			}
		}
	}
	e.Born, e.Host = stack.CreatedAt, host
	if e.Jobs == nil {
		e.Jobs = map[string]scheduledJob{}
	}
}

// forget drops the schedule of the job or save and keeps its pause.
func (e *scheduledStack) forget(save bool, name string, j scheduledJob) {
	if j.Paused == nil {
		delete(e.kind(save), name)
		return
	}
	e.put(save, name, scheduledJob{Paused: j.Paused})
}

func (e scheduledStack) clone() scheduledStack {
	e.Jobs, e.Saves = maps.Clone(e.Jobs), maps.Clone(e.Saves)
	return e
}

// ErrSchedulesUnread refuses a change while the saved schedules cannot be read.
var ErrSchedulesUnread = hostdeploy.Named("schedule_state_unavailable", hostdeploy.NewNotSent("what Brine knows of the job schedules cannot be read"))

// scheduleStore keeps the schedules, by stack. A file that cannot be read starts
// nothing and is never written over.
type scheduleStore struct {
	mu     sync.Mutex
	path   string // empty: in memory only
	stacks map[store.StackID]scheduledStack
	broken bool
}

func openScheduleStore(path string) *scheduleStore {
	s := &scheduleStore{path: path, stacks: map[store.StackID]scheduledStack{}}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s
	}
	if err == nil {
		err = json.Unmarshal(data, &s.stacks)
	}
	if err != nil {
		log.Printf("%s cannot be read, so no job is started by its schedule until it is restored or removed and Brine restarts: %v", path, err)
		s.broken, s.stacks = true, map[store.StackID]scheduledStack{}
	}
	return s
}

func (s *scheduleStore) unread() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.broken
}

func (s *scheduleStore) get(id store.StackID) scheduledStack {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stacks[id].clone()
}

func (s *scheduleStore) all() map[store.StackID]scheduledStack {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[store.StackID]scheduledStack{}
	for id, e := range s.stacks {
		out[id] = e.clone()
	}
	return out
}

// note saves what f makes of a stack's schedules. What the loop learns holds
// although it cannot be saved: the host's records still say what has run.
func (s *scheduleStore) note(id store.StackID, f func(*scheduledStack)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, changed := s.apply(id, f)
	if !changed {
		return
	}
	if err := s.save(next); err != nil && !s.broken {
		log.Printf("stack %s: what became of its job schedules could not be saved: %v", id, err)
	}
	s.stacks = next
}

// set is note for what a person asked: nothing changes where it cannot be saved.
func (s *scheduleStore) set(id store.StackID, f func(*scheduledStack)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return ErrSchedulesUnread
	}
	next, changed := s.apply(id, f)
	if !changed {
		return nil
	}
	if err := s.save(next); err != nil {
		log.Printf("stack %s: a pause or resume could not be saved: %v", id, err)
		return errors.New("the job schedules could not be saved, so nothing changed")
	}
	s.stacks = next
	return nil
}

// apply is all the schedules with what f makes of one stack's. s.mu is held.
func (s *scheduleStore) apply(id store.StackID, f func(*scheduledStack)) (map[store.StackID]scheduledStack, bool) {
	before, was := s.stacks[id]
	now := before.clone()
	f(&now)
	empty := len(now.Jobs)+len(now.Saves) == 0
	if empty && !was || reflect.DeepEqual(before, now) {
		return nil, false
	}
	next := maps.Clone(s.stacks)
	if empty {
		delete(next, id)
	} else {
		next[id] = now
	}
	return next, true
}

// save replaces the file whole. s.mu is held.
func (s *scheduleStore) save(stacks map[store.StackID]scheduledStack) error {
	if s.path == "" || s.broken {
		return nil
	}
	data, err := json.Marshal(stacks)
	if err != nil {
		return err
	}
	return ownerfile.Replace(s.path, data)
}
