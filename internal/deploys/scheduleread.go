package deploys

// Which schedules there are comes from the host's list of jobs, which has the
// saves too, and is of what was last deployed, never of the stack's files.

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// readSchedules reads the stack's jobs and notes their schedules. A list that
// cannot be read changes nothing.
func (s *Service) readSchedules(ctx context.Context, id store.StackID) {
	stack, err := s.stacks.Get(id)
	if errors.Is(err, store.ErrStackNotFound) {
		s.forgetSchedules(id)
		return
	}
	if err != nil {
		return
	}
	on, deploys := s.Host(stack)
	if !deploys || !s.mayHaveSchedules(stack, on) {
		return
	}
	list, err := s.Jobs(ctx, id)
	if err != nil {
		log.Printf("stack %s: its job schedules could not be read: %s", stack.Name, s.Reason(err))
	} else {
		s.takeSchedules(stack, on, list)
	}

	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	// A paired host that is not connected is read when it connects (HostSeen).
	// Nothing connects later for Brine's own.
	if err != nil && (noAnswer(err) || mayPass(err) || goesAway(hostdeploy.ReasonOf(err))) && ctx.Err() == nil {
		if _, unreachable := s.Client(on); unreachable == nil || on == hostdeploy.LocalHost {
			pause := min(max(askEvery, 2*s.sched.unread[id].pause), askSlow)
			s.sched.unread[id] = lookAgain{at: s.now().Add(pause), pause: pause}
			return
		}
	}
	delete(s.sched.unread, id)
}

// mayHaveSchedules reports whether the host is to be asked about the stack's
// jobs and saves: not where Brine's records say it deployed no job and no
// snapshot block, and it knows of none.
func (s *Service) mayHaveSchedules(stack *store.Stack, on string) bool {
	if e := s.schedules.get(stack.ID); len(e.Jobs)+len(e.Saves) > 0 {
		return true
	}
	jobs, err := s.Requests.DeployedJobsSince(stack.ID, stack.CreatedAt, on)
	if err != nil || len(jobs) > 0 {
		return true
	}
	saved, _, err := s.Requests.SavedServices(stack.ID, on)
	return err != nil || len(saved) > 0
}

// takeSchedules notes what the host's list says of the schedules of stack.
func (s *Service) takeSchedules(stack *store.Stack, on string, list host.JobList) {
	now := s.now().UTC()
	// A save that succeeded since a time was missed makes up for it.
	var saves []*hostdeploy.Record
	for _, j := range s.schedules.get(stack.ID).Saves {
		if !j.Missed.IsZero() {
			// Without the records the time stays missed.
			saves, _ = s.Records(stack.ID)
			break
		}
	}
	// noted is j with what the list says of its schedule.
	noted := func(j scheduledJob, schedule host.JobSchedule) scheduledJob {
		// Where the zone cannot be told, what was noted stays.
		zone := s.zoneFor(schedule)
		if zone == "" {
			zone = j.Zone
		}
		if j.Schedule != schedule || j.Zone != zone {
			j = j.changed(schedule, zone, now)
		}
		return j
	}
	s.schedules.note(stack.ID, func(e *scheduledStack) {
		e.of(stack, on)
		listed := map[string]bool{}
		for _, job := range list.Jobs {
			if !job.Manual || job.Removed || job.Schedule == (host.JobSchedule{}) {
				continue
			}
			listed[job.Name] = true
			j := noted(e.Jobs[job.Name], job.Schedule)
			if !j.Missed.IsZero() && scheduledSince(j.Missed, job.Current, job.Last) {
				j.Missed, j.MissedWhy = time.Time{}, ""
			}
			e.Jobs[job.Name] = j
		}
		for name, j := range e.Jobs {
			if !listed[name] {
				e.forget(false, name, j)
			}
		}
		saved := map[string]bool{}
		for _, save := range list.Saves {
			if save.Schedule == (host.JobSchedule{}) {
				continue
			}
			saved[save.Service] = true
			j := noted(e.Saves[save.Service], save.Schedule)
			if !j.Missed.IsZero() && savedSince(saves, save.Service, j.Missed) != nil {
				j.Missed, j.MissedWhy = time.Time{}, ""
			}
			e.put(true, save.Service, j)
		}
		for name, j := range e.Saves {
			if !saved[name] {
				e.forget(true, name, j)
			}
		}
	})
}

// scheduledSince reports whether one of runs was asked for by a schedule at or
// after due.
func scheduledSince(due time.Time, runs ...*host.JobRunRecord) bool {
	for _, r := range runs {
		if r != nil && r.Cause == host.JobRunBySchedule && !r.Asked.Before(due) {
			return true
		}
	}
	return false
}

// zoneFor is the name of the time zone that counts for schedule, "" where it
// cannot be told.
func (s *Service) zoneFor(schedule host.JobSchedule) string {
	if schedule.Zone != "" {
		return schedule.Zone
	}
	name, _, err := s.zone.Zone()
	if err != nil {
		return ""
	}
	return name
}

// rezoneSchedules notes each schedule whose time zone is another now as changed.
func (s *Service) rezoneSchedules() {
	now := s.now().UTC()
	for id := range s.schedules.all() {
		s.schedules.note(id, func(e *scheduledStack) {
			for _, save := range []bool{false, true} {
				for name, j := range e.kind(save) {
					if zone := s.zoneFor(j.Schedule); j.scheduled() && zone != "" && zone != j.Zone {
						e.put(save, name, j.changed(j.Schedule, zone, now))
					}
				}
			}
		})
	}
}
