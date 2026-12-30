package deploys

// What pages and the API ask and change of the job schedules.

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/store"
)

// Scheduled is what Brine knows of a job with a schedule.
type Scheduled struct {
	// Zone is the time zone that counts for the schedule, "" where it cannot be
	// told.
	Zone string
	// Next is its next time, zero where paused or not known.
	Next time.Time
	// Paused is who paused it and since when, or nil.
	Paused *Pause
	// Due is the last due time that did not start, or zero, and Why why.
	Due time.Time
	Why string
}

// Overdue is a job that missed a time, and has neither been started by its
// schedule nor succeeded since.
type Overdue struct {
	At  time.Time
	Why string
}

// ErrNoSchedule refuses to pause or resume a job that has no schedule.
var ErrNoSchedule = hostdeploy.Named("no_schedule", hostdeploy.NewNotSent("the job has no schedule"))

// scheduleHost is the host the stack's schedules are noted by, also while it
// cannot deploy.
func (s *Service) scheduleHost(stack *store.Stack) string {
	if on, deploys := s.Host(stack); deploys {
		return on
	}
	return cmp.Or(stack.Host, hostdeploy.LocalHost)
}

// schedulesOf are the schedules noted of stack, whatever host it is on now.
func (s *Service) schedulesOf(stack *store.Stack) map[string]scheduledJob {
	e := s.schedules.get(stack.ID)
	e.of(stack, s.scheduleHost(stack))
	return e.Jobs
}

// ScheduleOf is what is known of a job whose last deploy gave it schedule.
func (s *Service) ScheduleOf(stack *store.Stack, job string, schedule host.JobSchedule) Scheduled {
	j := s.schedulesOf(stack)[job]
	out := Scheduled{Zone: s.zoneFor(schedule), Paused: j.Paused}
	if j.Schedule == schedule && !j.Done.IsZero() && j.Why != "" {
		out.Due, out.Why = j.Done, j.Why
	}
	s.sched.mu.Lock()
	if r, ok := s.sched.retries[jobOf{stack.ID, job}]; ok && j.Paused == nil && r.due.After(j.Done) {
		out.Due, out.Why = r.due, r.why
	}
	s.sched.mu.Unlock()
	if s.schedules.unread() {
		out.Why = "schedule_state_unavailable"
		return out
	}
	loc, err := jobclock.Zone(out.Zone)
	if err == nil && j.Paused == nil {
		out.Next = jobclock.Next(schedule, loc, s.now())
	}
	return out
}

// overdueJobs are the jobs of stack that are overdue, by job.
func (s *Service) overdueJobs(stack *store.Stack) map[string]Overdue {
	var out map[string]Overdue
	for name, j := range s.schedulesOf(stack) {
		if j.scheduled() && j.Paused == nil && !j.Missed.IsZero() {
			if out == nil {
				out = map[string]Overdue{}
			}
			out[name] = Overdue{At: j.Missed, Why: j.MissedWhy}
		}
	}
	return out
}

// PauseJob keeps the job from being started by its schedule until it is resumed.
func (s *Service) PauseJob(ctx context.Context, id store.StackID, by, job string) error {
	return s.changeSchedule(ctx, id, job, func(j scheduledJob) scheduledJob {
		if j.Paused == nil {
			j.Paused = &Pause{At: s.now().UTC(), By: hostdeploy.ActorName(by)}
			j.Why, j.Missed, j.MissedWhy = "", time.Time{}, ""
		}
		return j
	})
}

// ResumeJob ends a pause. The times that passed meanwhile do not run.
func (s *Service) ResumeJob(ctx context.Context, id store.StackID, job string) error {
	return s.changeSchedule(ctx, id, job, func(j scheduledJob) scheduledJob {
		if j.Paused != nil {
			j.Paused, j.Since, j.Done = nil, s.now().UTC(), time.Time{}
		}
		return j
	})
}

func (s *Service) changeSchedule(ctx context.Context, id store.StackID, job string, change func(scheduledJob) scheduledJob) error {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return err
	}
	if s.schedules.unread() {
		return ErrSchedulesUnread
	}
	if _, known := s.schedulesOf(stack)[job]; !known {
		// Just deployed, or the host was away when it was to be read.
		s.readSchedules(ctx, id)
		if _, known = s.schedulesOf(stack)[job]; !known {
			return ErrNoSchedule
		}
	}
	on := s.scheduleHost(stack)
	err = s.schedules.set(id, func(e *scheduledStack) {
		e.of(stack, on)
		if j, ok := e.Jobs[job]; ok {
			e.Jobs[job] = change(j)
		}
	})
	if err != nil {
		return err
	}
	s.sched.mu.Lock()
	delete(s.sched.retries, jobOf{id, job})
	s.sched.mu.Unlock()
	s.wakeSchedules()
	return nil
}

// SchedulesUnread is ErrSchedulesUnread while what Brine keeps of the job
// schedules cannot be read.
func (s *Service) SchedulesUnread() error {
	if s.schedules.unread() {
		return ErrSchedulesUnread
	}
	return nil
}

// TimeZone is the time zone of a schedule that names none, and where it comes
// from.
func (s *Service) TimeZone() (string, jobclock.From, error) { return s.zone.Zone() }

// FixTimeZone has the zone that the settings file names count.
func (s *Service) FixTimeZone(name string) error { return s.zone.Fix(name) }

// SetTimeZone saves the time zone an owner chose, or with "" clears it.
func (s *Service) SetTimeZone(name string) error {
	var err error
	if name == "" {
		err = s.zone.Clear()
	} else {
		err = s.zone.Set(name)
	}
	if errors.Is(err, jobclock.ErrZone) {
		return hostdeploy.Named("invalid_time_zone", err)
	}
	if err != nil {
		return err
	}
	s.rezoneSchedules()
	s.wakeSchedules()
	return nil
}
