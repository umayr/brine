package deploys

// The clock of the schedules of jobs and saves. It sleeps until the next time
// that is due, and asks a host only then, when a deploy ended and when the host
// connects.

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/store"
)

const (
	// scheduleSleep is the longest the loop sleeps without looking at the clock:
	// a timer follows neither a clock that is set nor a machine that slept.
	scheduleSleep = time.Minute
	// startsPerHost is how many starts of jobs go to one host side by side, and
	// how many saves. A save runs long, so it takes no start's place.
	startsPerHost = 2
)

// scheduler is the loop of the job schedules.
type scheduler struct {
	mu   sync.Mutex
	wake chan struct{}
	// asked are the stacks whose list of jobs is to be read, unread those whose
	// host did not answer, and busy those being worked on.
	asked, busy map[store.StackID]bool
	unread      map[store.StackID]lookAgain
	// saving are those whose saves are being worked on, apart from busy: a save
	// runs long, and jobs are not kept waiting for its goroutine.
	saving map[store.StackID]bool
	// retries are the due times that are asked again.
	retries map[dueKey]retry
	// slots holds back the starts of each host.
	slots map[string]chan struct{}
	going sync.WaitGroup
}

// dueKey is a job of a stack, or with save the save of one service's data.
type dueKey struct {
	stack store.StackID
	name  string
	save  bool
}

// retry is one due time that did not start yet, why, and when it is tried again.
type retry struct {
	due, at time.Time
	pause   time.Duration
	why     string
}

func newScheduler() scheduler {
	return scheduler{wake: make(chan struct{}, 1), asked: map[store.StackID]bool{}, busy: map[store.StackID]bool{},
		unread: map[store.StackID]lookAgain{}, saving: map[store.StackID]bool{}, retries: map[dueKey]retry{}, slots: map[string]chan struct{}{}}
}

func (s *Service) wakeSchedules() {
	select {
	case s.sched.wake <- struct{}{}:
	default:
	}
}

// RunSchedules starts jobs, and saves services' data, at the times of their
// schedules until ctx ends. Nothing is asked of a host while nothing has one.
func (s *Service) RunSchedules(ctx context.Context) {
	defer s.sched.going.Wait()
	s.rezoneSchedules()
	s.askAllSchedules()
	for ctx.Err() == nil {
		var timer <-chan time.Time
		if next := s.schedulePass(ctx); !next.IsZero() {
			timer = s.waiter.after(min(max(0, next.Sub(s.now())), scheduleSleep))
		}
		select {
		case <-ctx.Done():
		case <-s.sched.wake:
		case <-timer:
		}
	}
}

// schedulePass starts, beside the loop, the work that is due, and says when the
// next is, or zero.
func (s *Service) schedulePass(ctx context.Context) (next time.Time) {
	now := s.now()
	sooner := func(at time.Time) {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	all := s.schedules.all()

	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	for id, again := range s.sched.unread {
		switch {
		case again.at.IsZero():
		case !now.Before(again.at):
			s.sched.asked[id] = true
			s.sched.unread[id] = lookAgain{pause: again.pause}
		default:
			sooner(again.at)
		}
	}
	due, saves := map[store.StackID][]string{}, map[store.StackID][]string{}
	for id, e := range all {
		for _, save := range []bool{false, true} {
			for name, j := range e.kind(save) {
				slot, loc := s.dueSlot(j, now)
				if loc == nil {
					continue
				}
				sooner(jobclock.Next(j.Schedule, loc, now))
				switch r, again := s.sched.retries[dueKey{id, name, save}]; {
				case slot.IsZero():
				case again && r.due.Equal(slot) && now.Before(r.at):
					sooner(r.at)
				case save:
					saves[id] = append(saves[id], name)
				default:
					due[id] = append(due[id], name)
				}
			}
		}
	}
	work := map[store.StackID]bool{}
	for id := range s.sched.asked {
		work[id] = true
	}
	for id := range due {
		work[id] = true
	}
	for id := range work {
		if s.sched.busy[id] {
			continue
		}
		read := s.sched.asked[id]
		delete(s.sched.asked, id)
		s.sched.busy[id] = true
		s.sched.going.Go(func() { s.scheduleWork(ctx, id, read, due[id]) })
	}
	// After the stack's jobs, whose end wakes the loop: a job that is due with a
	// save is started before the save holds the stack.
	for id, services := range saves {
		if s.sched.busy[id] || s.sched.saving[id] {
			continue
		}
		s.sched.saving[id] = true
		s.sched.going.Go(func() { s.scheduleSaves(ctx, id, services) })
	}
	return next
}

// dueSlot is the due time of j that is to be dealt with now, or zero. loc is nil
// for a job that is not run by its schedule now.
func (s *Service) dueSlot(j scheduledJob, now time.Time) (slot time.Time, loc *time.Location) {
	if !j.scheduled() || j.Paused != nil {
		return time.Time{}, nil
	}
	name := s.zoneFor(j.Schedule)
	// A zone that is another since the job was noted is noted first.
	if name == "" || name != j.Zone {
		return time.Time{}, nil
	}
	loc, err := jobclock.Zone(name)
	if err != nil {
		return time.Time{}, nil
	}
	if slot = jobclock.Latest(j.Schedule, loc, now); !slot.After(j.Since) || !slot.After(j.Done) {
		return time.Time{}, loc
	}
	return slot, loc
}

// scheduleWork reads one stack's list where that was asked, and deals with its
// due jobs one after another: each start holds the stack.
func (s *Service) scheduleWork(ctx context.Context, id store.StackID, read bool, jobs []string) {
	if read {
		s.readSchedules(ctx, id)
	}
	for _, job := range jobs {
		if ctx.Err() == nil {
			s.startDueJob(ctx, id, job)
		}
	}
	s.sched.mu.Lock()
	delete(s.sched.busy, id)
	s.sched.mu.Unlock()
	s.wakeSchedules()
}

// askSchedules has the lists of jobs of the stacks read.
func (s *Service) askSchedules(ids ...store.StackID) {
	s.sched.mu.Lock()
	for _, id := range ids {
		s.sched.asked[id] = true
	}
	s.sched.mu.Unlock()
	s.wakeSchedules()
}

// hurrySchedules has what is asked again of the stacks asked now.
func (s *Service) hurrySchedules(ids ...store.StackID) {
	s.sched.mu.Lock()
	for _, id := range ids {
		for key, r := range s.sched.retries {
			if key.stack == id {
				r.at = time.Time{}
				s.sched.retries[key] = r
			}
		}
	}
	s.sched.mu.Unlock()
	s.wakeSchedules()
}

// askAllSchedules has every stack read, and forgets those that are gone.
func (s *Service) askAllSchedules() {
	stacks, err := s.stacks.List()
	if err != nil {
		log.Printf("the stacks cannot be listed, so their job schedules are not read: %v", err)
		return
	}
	for _, st := range stacks {
		s.askSchedules(st.ID)
	}
	for id := range s.schedules.all() {
		if _, err := s.stacks.Get(id); errors.Is(err, store.ErrStackNotFound) {
			s.forgetSchedules(id)
		}
	}
}

func (s *Service) forgetSchedules(id store.StackID) {
	s.schedules.note(id, func(e *scheduledStack) { e.Jobs, e.Saves = nil, nil })
}

// scheduleRequestEnded hears each request that got its outcome. A deploy or a
// removal may have changed the schedules, and any other may have freed a stack.
func (s *Service) scheduleRequestEnded(rec *hostdeploy.Record) {
	// A start of the clock's own says nothing new, and would be tried again at
	// once, as would a save that the host declined. A save that ran frees the
	// stack for what waited for it.
	if rec.Scheduled && (rec.ActionName() != hostdeploy.ActionSave || rec.Outcome == hostdeploy.OutcomeDeclined) {
		return
	}
	action := rec.ActionName()
	if rec.Outcome != hostdeploy.OutcomeDeclined && (hostdeploy.IsDeploy(action) || action == hostdeploy.ActionDown || action == hostdeploy.ActionTeardown) {
		s.askSchedules(rec.StackID)
	}
	s.hurrySchedules(rec.StackID)
}
