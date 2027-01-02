package deploys

// What pages and the API ask and change of the schedules of jobs and saves.

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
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

// ErrNoSaveSchedule is ErrNoSchedule of a save.
var ErrNoSaveSchedule = hostdeploy.Named("no_schedule", hostdeploy.NewNotSent("the save has no schedule"))

// scheduleHost is the host the stack's schedules are noted by, also while it
// cannot deploy.
func (s *Service) scheduleHost(stack *store.Stack) string {
	if on, deploys := s.Host(stack); deploys {
		return on
	}
	return cmp.Or(stack.Host, hostdeploy.LocalHost)
}

// schedulesOf are the schedules noted of stack, whatever host it is on now.
func (s *Service) schedulesOf(stack *store.Stack) scheduledStack {
	e := s.schedules.get(stack.ID)
	e.of(stack, s.scheduleHost(stack))
	return e
}

// ScheduleOf is what is known of a job whose last deploy gave it schedule.
func (s *Service) ScheduleOf(stack *store.Stack, job string, schedule host.JobSchedule) Scheduled {
	return s.scheduledOf(stack, job, false, schedule)
}

// SaveScheduleOf is ScheduleOf for the save of a service's data.
func (s *Service) SaveScheduleOf(stack *store.Stack, service string, schedule host.JobSchedule) Scheduled {
	return s.scheduledOf(stack, service, true, schedule)
}

func (s *Service) scheduledOf(stack *store.Stack, name string, save bool, schedule host.JobSchedule) Scheduled {
	j := s.schedulesOf(stack).kind(save)[name]
	out := Scheduled{Zone: s.zoneFor(schedule), Paused: j.Paused}
	if j.Schedule == schedule && !j.Done.IsZero() && j.Why != "" {
		out.Due, out.Why = j.Done, j.Why
	}
	s.sched.mu.Lock()
	if r, ok := s.sched.retries[dueKey{stack.ID, name, save}]; ok && j.Paused == nil && r.due.After(j.Done) {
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
	return missedOf(s.schedulesOf(stack).Jobs)
}

// overdueSaves are the services of stack whose save is overdue, by service: a
// time was missed, and no save of it has succeeded since, by schedule or by hand.
func (s *Service) overdueSaves(stack *store.Stack) map[string]Overdue {
	out := missedOf(s.schedulesOf(stack).Saves)
	if len(out) == 0 {
		return out
	}
	// Records that cannot be read leave the time missed.
	records, _ := s.Records(stack.ID)
	maps.DeleteFunc(out, func(service string, o Overdue) bool { return savedSince(records, service, o.At) != nil })
	return out
}

func missedOf(schedules map[string]scheduledJob) map[string]Overdue {
	var out map[string]Overdue
	for name, j := range schedules {
		if j.scheduled() && j.Paused == nil && !j.Missed.IsZero() {
			if out == nil {
				out = map[string]Overdue{}
			}
			out[name] = Overdue{At: j.Missed, Why: j.MissedWhy}
		}
	}
	return out
}

// savesScheduled reports whether a save of the stack's data has a schedule that
// counts, or whether one has cannot be told.
func (s *Service) savesScheduled(stack *store.Stack, counts func(scheduledJob) bool) bool {
	for _, j := range s.schedulesOf(stack).Saves {
		if j.scheduled() && counts(j) {
			return true
		}
	}
	return s.schedules.unread() && s.MaySaveData(stack)
}

// MaySaveData is whether the last deploy gave a service a snapshot block, with a
// schedule or without, or true where that cannot be told. The host is not asked.
func (s *Service) MaySaveData(stack *store.Stack) bool {
	services, _, err := s.Requests.SavedServices(stack.ID, s.scheduleHost(stack))
	return err != nil || len(services) > 0
}

// HasSaveSchedules is whether the last deploy gave a save a schedule, as far as
// Brine noted it, paused or not, or true where that cannot be told. The host is
// not asked.
func (s *Service) HasSaveSchedules(stack *store.Stack) bool {
	return s.savesScheduled(stack, func(scheduledJob) bool { return true })
}

// savesBySchedule is HasSaveSchedules of one that is not paused: a paused one saves
// nothing, and is no backup.
func (s *Service) savesBySchedule(stack *store.Stack) bool {
	return s.savesScheduled(stack, func(j scheduledJob) bool { return j.Paused == nil })
}

// backupJobScheduled reports whether the stack's backup job has a schedule that
// is not paused, or whether it has cannot be told.
func (s *Service) backupJobScheduled(stack *store.Stack) bool {
	if stack.BackupJob == "" {
		return false
	}
	if j := s.schedulesOf(stack).Jobs[stack.BackupJob]; j.scheduled() {
		return j.Paused == nil
	}
	return s.schedules.unread()
}

// Schedules are the schedules that the last deploy gave the stack's jobs, by
// job, and its saves, by service, paused or not, as Brine noted them. The host
// is not asked.
func (s *Service) Schedules(stack *store.Stack) (jobs, saves map[string]host.JobSchedule) {
	noted := s.schedulesOf(stack)
	of := func(all map[string]scheduledJob) map[string]host.JobSchedule {
		out := map[string]host.JobSchedule{}
		for name, j := range all {
			if j.scheduled() {
				out[name] = j.Schedule
			}
		}
		return out
	}
	return of(noted.Jobs), of(noted.Saves)
}

// DeployedJobNames are the jobs of what was last deployed of the stack, with a
// schedule or without, as Brine's records say. The host is not asked.
func (s *Service) DeployedJobNames(stack *store.Stack) ([]string, error) {
	return s.Requests.DeployedJobsSince(stack.ID, stack.CreatedAt, s.scheduleHost(stack))
}

// RecipeBackup is what "Backup" runs of a stack, as last deployed: its backup job
// where the deploy has it, else, with job "", a save of its data where a service
// has a snapshot block. A schedule makes no difference. any is false where it has
// neither, and err says that this cannot be told.
func (s *Service) RecipeBackup(stack *store.Stack) (job string, any bool, err error) {
	if err := s.SchedulesUnread(); err != nil {
		return "", false, err
	}
	if stack.BackupJob != "" {
		jobs, err := s.DeployedJobNames(stack)
		if err != nil {
			return "", false, err
		}
		if slices.Contains(jobs, stack.BackupJob) {
			return stack.BackupJob, true, nil
		}
	}
	services, _, err := s.Requests.SavedServices(stack.ID, s.scheduleHost(stack))
	return "", len(services) > 0, err
}

// PauseJob keeps the job from being started by its schedule until it is resumed.
func (s *Service) PauseJob(ctx context.Context, id store.StackID, by, job string) error {
	return s.changeSchedule(ctx, id, job, false, s.pause(by))
}

// PauseSave keeps the service's data from being saved by its schedule until it
// is resumed.
func (s *Service) PauseSave(ctx context.Context, id store.StackID, by, service string) error {
	return s.changeSchedule(ctx, id, service, true, s.pause(by))
}

func (s *Service) pause(by string) func(scheduledJob) scheduledJob {
	return func(j scheduledJob) scheduledJob {
		if j.Paused == nil {
			j.Paused = &Pause{At: s.now().UTC(), By: hostdeploy.ActorName(by)}
			j.Why, j.Missed, j.MissedWhy = "", time.Time{}, ""
		}
		return j
	}
}

// ResumeJob ends a pause. The times that passed meanwhile do not run.
func (s *Service) ResumeJob(ctx context.Context, id store.StackID, job string) error {
	return s.changeSchedule(ctx, id, job, false, s.resume)
}

// ResumeSave is ResumeJob for the save of a service's data.
func (s *Service) ResumeSave(ctx context.Context, id store.StackID, service string) error {
	return s.changeSchedule(ctx, id, service, true, s.resume)
}

func (s *Service) resume(j scheduledJob) scheduledJob {
	if j.Paused != nil {
		j.Paused, j.Since, j.Done = nil, s.now().UTC(), time.Time{}
	}
	return j
}

func (s *Service) changeSchedule(ctx context.Context, id store.StackID, name string, save bool, change func(scheduledJob) scheduledJob) error {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return err
	}
	if s.schedules.unread() {
		return ErrSchedulesUnread
	}
	if _, known := s.schedulesOf(stack).kind(save)[name]; !known {
		// Just deployed, or the host was away when it was to be read.
		s.readSchedules(ctx, id)
		if _, known = s.schedulesOf(stack).kind(save)[name]; !known {
			if save {
				return ErrNoSaveSchedule
			}
			return ErrNoSchedule
		}
	}
	on := s.scheduleHost(stack)
	err = s.schedules.set(id, func(e *scheduledStack) {
		e.of(stack, on)
		if j, ok := e.kind(save)[name]; ok {
			e.put(save, name, change(j))
		}
	})
	if err != nil {
		return err
	}
	s.sched.mu.Lock()
	delete(s.sched.retries, dueKey{id, name, save})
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
