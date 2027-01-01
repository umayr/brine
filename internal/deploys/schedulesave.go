package deploys

// The due saves of a stack's data. Those due at one moment are one request that
// names them. A save holds its stack while it runs, so it waits for what holds
// the stack now, and Brine's records say whether a time was dealt with: the host
// keeps no run of a save.

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Why a due save did not start, besides what a job's and a refusal say.
const (
	whyMoving  = "stack_moving"
	whyStopped = "nothing_running"
)

// scheduleSaves deals with the due saves of one stack, one request after another
// in the order of their times.
func (s *Service) scheduleSaves(ctx context.Context, id store.StackID, services []string) {
	slices.Sort(services)
	at := map[time.Time][]string{}
	for _, service := range services {
		if due := s.dueAt(dueKey{id, service, true}); !due.IsZero() {
			at[due.UTC()] = append(at[due.UTC()], service)
		}
	}
	for _, due := range slices.SortedFunc(maps.Keys(at), time.Time.Compare) {
		if ctx.Err() == nil {
			s.startDueSaves(ctx, id, due, at[due])
		}
	}
	s.sched.mu.Lock()
	delete(s.sched.saving, id)
	s.sched.mu.Unlock()
	s.wakeSchedules()
}

// startDueSaves deals with the saves of services that were due at one moment.
func (s *Service) startDueSaves(ctx context.Context, id store.StackID, at time.Time, services []string) {
	stack, on, deploys, release, ok := s.dueStack(ctx, id, services, true)
	if !ok {
		return
	}
	defer release()
	var dues []due
	for _, service := range services {
		// One whose time is another since it waited for its turn goes apart.
		if d, ok := s.newDue(stack, on, service, true); ok && d.at.Equal(at) {
			dues = append(dues, d)
		}
	}
	switch {
	case len(dues) == 0:
	case !deploys:
		s.endSaves(ctx, dues, func(due) (ending, string) { return endMissed, "host_not_deployable" })
	default:
		s.trySaves(ctx, dues)
	}
}

func (s *Service) endSaves(ctx context.Context, dues []due, end func(due) (ending, string)) {
	for _, d := range dues {
		e, why := end(d)
		if ctx.Err() == nil {
			s.endDue(d, e, why)
		}
	}
}

// trySaves saves the data of the services for their due time, unless it was
// dealt with or cannot be.
func (s *Service) trySaves(ctx context.Context, dues []due) {
	stack, on := dues[0].stack, dues[0].host
	all := func(end func(due) (ending, string)) { s.endSaves(ctx, dues, end) }
	failed := func(err error, why string) {
		all(func(d due) (ending, string) { return d.failed(err, why) })
	}
	later := func(why string) {
		all(func(d due) (ending, string) { return d.later(why) })
	}
	records, err := s.Records(stack.ID)
	if err != nil {
		failed(err, "state_unavailable")
		return
	}
	if s.heldFromSave(stack.ID, records) {
		all(due.held)
		return
	}
	// A save without an answer is asked about before another is sent.
	open, err := s.saveUnanswered(ctx, stack, on, records)
	if err == nil {
		records, err = s.Records(stack.ID)
	}
	if err != nil {
		failed(err, s.Reason(err))
		return
	}
	dues = slices.DeleteFunc(dues, func(d due) bool {
		done := savedBySchedule(records, d.job, d.at)
		if done {
			s.endDue(d, endStarted, "")
		}
		return done
	})
	switch {
	case len(dues) == 0:
		return
	case open:
		later(whyOpen)
		return
	case s.Requests.Moving(stack.ID) != nil:
		later(whyMoving)
		return
	case s.Requests.Occupied(stack.ID, stack.CreatedAt):
		later(whyBusy)
		return
	}
	list, err := s.Jobs(ctx, stack.ID)
	if err != nil {
		failed(err, s.Reason(err))
		return
	}
	s.takeSchedules(stack, on, list)
	var send []due
	for _, d := range dues {
		end, why := endGone, ""
		switch {
		case !s.stillDue(d):
		case d.late:
			end, why = d.later(cmp.Or(d.before, whyMissed))
		case s.schedules.unread():
			end, why = endMissed, "schedule_state_unavailable"
		default:
			send = append(send, d)
			continue
		}
		s.endDue(d, end, why)
	}
	if len(send) > 0 {
		s.sendSaves(ctx, send)
	}
}

// heldFromSave reports whether the stack is being deployed, or a deploy, a save
// or a person's reviewed plan waits for jobs there.
func (s *Service) heldFromSave(id store.StackID, records []*hostdeploy.Record) bool {
	if slices.ContainsFunc(records, func(r *hostdeploy.Record) bool {
		return hostdeploy.IsDeploy(r.ActionName()) && r.Unresolved() && r.Outcome != hostdeploy.OutcomeUnknown
	}) {
		return true
	}
	w, err := s.held.get(id)
	// Nothing waits while it cannot be read. What was told not now holds no save
	// up: a save asks for itself.
	return err == nil && (w.Review != "" || w.Deploy != nil && !w.Deploy.NotNow)
}

// saveUnanswered asks after earlier saves of the stack that have no answer, and
// reports whether one still has none.
func (s *Service) saveUnanswered(ctx context.Context, stack *store.Stack, host string, records []*hostdeploy.Record) (open bool, err error) {
	for _, r := range records {
		if r.ActionName() != hostdeploy.ActionSave || !r.Unresolved() {
			continue
		}
		rec, _, err := s.Requests.Refresh(ctx, stack.ID, r.RequestID, host)
		if err != nil {
			return false, err
		}
		open = open || rec.Unresolved()
	}
	return open, nil
}

// savedBySchedule reports whether Brine's records have a scheduled save of
// service, sent at or after at, that the host ran, however it ended.
func savedBySchedule(records []*hostdeploy.Record, service string, at time.Time) bool {
	return slices.ContainsFunc(records, func(r *hostdeploy.Record) bool {
		return r.Scheduled && saves(r, service) && r.Final() && !r.Fenced && r.Outcome != hostdeploy.OutcomeDeclined && !r.Sent().Before(at)
	})
}

// saves reports whether r is a sent save of the service's data.
func saves(r *hostdeploy.Record, service string) bool {
	if r.ActionName() != hostdeploy.ActionSave || r.SentAt == nil {
		return false
	}
	named := r.SavedNames()
	return len(named) == 0 || slices.Contains(named, service)
}

// savedSince is a save of service that succeeded, sent at or after at, or nil.
func savedSince(records []*hostdeploy.Record, service string, at time.Time) *hostdeploy.Record {
	i := slices.IndexFunc(records, func(r *hostdeploy.Record) bool {
		return saves(r, service) && r.Outcome == hostdeploy.OutcomeSucceeded && !r.Sent().Before(at)
	})
	if i < 0 {
		return nil
	}
	return records[i]
}

// LastSaves are the newest save of the service's data that reached its host, and
// the newest that succeeded, of records, by hand or by schedule. A scheduled one
// that the host declined is none: it may have been sent again.
func LastSaves(records []*hostdeploy.Record, service string) (last, succeeded *hostdeploy.Record) {
	for _, r := range records {
		if !saves(r, service) || r.Fenced || r.Scheduled && r.Outcome == hostdeploy.OutcomeDeclined {
			continue
		}
		if last == nil || r.Sent().After(last.Sent()) {
			last = r
		}
		if r.Outcome == hostdeploy.OutcomeSucceeded && (succeeded == nil || r.Sent().After(succeeded.Sent())) {
			succeeded = r
		}
	}
	return last, succeeded
}

// running is a save that a run of a job is in the way of: it waits as long as a
// due job may, and is then left out, not missed.
func (d due) running() (ending, string) {
	switch {
	case d.late && d.before == whyNotNow:
		return endMissed, whyNotNow
	case d.late:
		return endSkipped, whyRuns
	}
	return endAgain, whyRuns
}

// notNow is a save that a service said not now to: it is tried as long as a due
// job may wait, and is then missed, not left out.
func (d due) notNow() (ending, string) {
	if d.late {
		return endMissed, whyNotNow
	}
	return endAgain, whyNotNow
}

// sendSaves saves the data of the services with what was last deployed, as the
// backup of a stack's data does, and notes what became of each time.
func (s *Service) sendSaves(ctx context.Context, dues []due) {
	stack := dues[0].stack
	services := make([]string, len(dues))
	for i, d := range dues {
		services[i] = d.job
	}
	// Why the plan is not sent after all.
	heldBack, notDue := errors.New("something waits at the stack"), errors.New("a save is not due any more")
	var sent func(started bool)
	audit := func() func(bool) {
		if s.auditSave == nil {
			return func(bool) {}
		}
		return s.auditSave(stack, services)
	}
	out, err := s.automate(ctx, stack.ID, hostdeploy.PlanInput{Actor: scheduleActor, Action: hostdeploy.ActionSave, Services: services,
		DeployOptions: hostdeploy.DeployOptions{RemoveSnapshots: hostdeploy.IfSupported},
		SendOptions:   hostdeploy.SendOptions{Scheduled: true},
		Check: func(*hostdeploy.Record) error {
			switch {
			case slices.ContainsFunc(dues, func(d due) bool { return !s.stillDue(d) }):
				return notDue
			case s.heldFromSave(stack.ID, nil):
				return heldBack
			}
			return nil
		}}, func() error {
		sent = audit()
		return nil
	})
	record := out.Record
	ran := false
	var end func(due) (ending, string)
	switch {
	case errors.Is(err, notDue):
		end = func(d due) (ending, string) {
			if !s.stillDue(d) {
				return endGone, ""
			}
			return endAgain, whyBusy
		}
	case errors.Is(err, heldBack):
		end = due.held
	case errors.Is(err, hostdeploy.ErrNothingRunning):
		// What someone stopped is left so, and needs no word.
		end = func(due) (ending, string) { return endSkipped, whyStopped }
	case !out.Sent && hostdeploy.HeldBy(out, err) != nil:
		end = due.running
	case err != nil:
		why := s.Reason(err)
		if reason := hostdeploy.ReasonOf(err); reason != "" {
			why = string(reason)
		}
		end = func(d due) (ending, string) { return d.failed(err, why) }
	case !record.Final():
		end = func(d due) (ending, string) { return d.later("host_no_answer") }
	case record.Outcome == hostdeploy.OutcomeDeclined && record.Reason == host.ReasonJobRunning:
		end = due.running
	case record.NotNowDeclined() != nil:
		end = due.notNow
	case record.Outcome == hostdeploy.OutcomeDeclined:
		refused := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: string(record.Reason), Detail: hostdeploy.ResultOf(record).GetDetail(), Job: hostdeploy.ResultOf(record).GetJob()}}
		end = func(d due) (ending, string) { return d.failed(refused, string(record.Reason)) }
	default:
		// The record says how it ended.
		ran = true
		end = func(due) (ending, string) { return endStarted, "" }
	}
	missed := false
	s.endSaves(ctx, dues, func(d due) (ending, string) {
		e, why := end(d)
		missed = missed || e == endMissed
		return e, why
	})
	switch {
	case sent != nil:
		sent(ran)
	case missed:
		audit()(false)
	}
}
