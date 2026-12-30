package deploys

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// afterDeployActor starts a job again where no record says who deployed.
const afterDeployActor = "brine"

// startAgain is what Brine knows of the jobs deploys stopped.
type startAgain struct {
	mu sync.Mutex
	// asked are the stacks to look at, connected the paired hosts that were
	// there at the last reading, and busy the stacks being looked at.
	asked, busy map[store.StackID]bool
	connected   map[string]bool
	// why is why a job was not started again, by stack and job.
	why map[store.StackID]map[string]string
	// silent are the stacks whose host did not answer, and when each is looked
	// at again.
	silent map[store.StackID]lookAgain
}

// lookAgain is one such stack. at is zero while it is being looked at.
type lookAgain struct {
	at    time.Time
	pause time.Duration
}

func newStartAgain() startAgain {
	return startAgain{asked: map[store.StackID]bool{}, busy: map[store.StackID]bool{},
		connected: map[string]bool{}, why: map[store.StackID]map[string]string{}, silent: map[store.StackID]lookAgain{}}
}

// NotStartedAgain is why jobs that a deploy stopped were not started again, by
// job. Each is tried again after the next deploy.
func (s *Service) NotStartedAgain(id store.StackID) map[string]string {
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	return maps.Clone(s.starts.why[id])
}

// requestEnded hears each request that got its outcome. One that may have
// stopped a run, and did not itself end the job's, has the stack looked at.
func (s *Service) requestEnded(rec *hostdeploy.Record) {
	s.runsChanged(rec.StackID)
	s.scheduleRequestEnded(rec)
	switch rec.ActionName() {
	case hostdeploy.ActionStop, hostdeploy.ActionDown, hostdeploy.ActionTeardown,
		hostdeploy.ActionJob, hostdeploy.ActionJobStart:
		return
	}
	if rec.Outcome == hostdeploy.OutcomeDeclined {
		return
	}
	s.askStartDue(rec.StackID)
}

func (s *Service) askStartDue(ids ...store.StackID) {
	if len(ids) == 0 {
		return
	}
	s.starts.mu.Lock()
	for _, id := range ids {
		s.starts.asked[id] = true
	}
	s.starts.mu.Unlock()
	s.wakeWaits()
}

// HostSeen notes a reading of a paired host. One that connects, or is there at
// the first reading, has its stacks looked at and their job schedules read.
func (s *Service) HostSeen(host string, connected bool) {
	s.starts.mu.Lock()
	was := s.starts.connected[host]
	s.starts.connected[host] = connected
	s.starts.mu.Unlock()
	if connected && !was {
		stacks := s.stacksOn(host)
		s.askStartDue(stacks...)
		s.askSchedules(stacks...)
		s.hurrySchedules(stacks...)
	}
}

// stacksOn are the stacks that deploy to host.
func (s *Service) stacksOn(host string) []store.StackID {
	stacks, err := s.stacks.List()
	if err != nil {
		log.Printf("the stacks cannot be listed, so no job is started again yet: %v", err)
		return nil
	}
	var out []store.StackID
	for _, st := range stacks {
		if on, deploys := s.Host(st); deploys && on == host {
			out = append(out, st.ID)
		}
	}
	return out
}

// startDueAsked looks, beside the loop, at each stack that was asked for or is
// due again, and says when the next is due, or zero.
func (s *Service) startDueAsked(ctx context.Context) (next time.Time) {
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	for id, again := range s.starts.silent {
		switch {
		case again.at.IsZero():
		case !s.now().Before(again.at):
			s.starts.asked[id] = true
			s.starts.silent[id] = lookAgain{pause: again.pause}
		case next.IsZero() || again.at.Before(next):
			next = again.at
		}
	}
	for id := range s.starts.asked {
		if s.starts.busy[id] {
			continue
		}
		delete(s.starts.asked, id)
		s.starts.busy[id] = true
		s.waiter.going.Go(func() {
			s.StartDue(ctx, id)
			s.starts.mu.Lock()
			delete(s.starts.busy, id)
			more := s.starts.asked[id]
			s.starts.mu.Unlock()
			if more {
				s.wakeWaits()
			}
		})
	}
	return next
}

// StartDue starts again, as last deployed, the jobs of a stack whose runs a
// deploy stopped. Dill clears the mark in the start, so none is started twice.
func (s *Service) StartDue(ctx context.Context, id store.StackID) {
	silent := s.startDue(ctx, id)
	s.starts.mu.Lock()
	if !silent || ctx.Err() != nil {
		delete(s.starts.silent, id)
		s.starts.mu.Unlock()
		return
	}
	pause := min(max(askEvery, 2*s.starts.silent[id].pause), askSlow)
	s.starts.silent[id] = lookAgain{at: s.now().Add(pause), pause: pause}
	s.starts.mu.Unlock()
	s.wakeWaits()
}

// startDue is StartDue's look. silent means that the host, which its client
// reaches, did not answer: nothing else would have it looked at again.
func (s *Service) startDue(ctx context.Context, id store.StackID) (silent bool) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return false
	}
	host, deploys := s.Host(stack)
	if !deploys || s.Requests.NotMoving(ctx, id) != nil {
		return false
	}
	// A paired host that is not connected is seen when it connects (HostSeen).
	// Nothing connects later for Brine's own.
	unanswered := func(err error) bool {
		if !noAnswer(err) {
			return false
		}
		_, unreachable := s.Client(host)
		return unreachable == nil || host == hostdeploy.LocalHost
	}
	due, err := s.dueRuns(ctx, id)
	if err != nil {
		log.Printf("stack %s: whether a deploy stopped a job is not known: %s", stack.Name, s.Reason(err))
		return unanswered(err)
	}
	why := map[string]string{}
	for _, job := range slices.Sorted(maps.Keys(due)) {
		// A start without an answer is asked about before another is sent.
		open, underWay, err := s.startUnanswered(ctx, stack, host, job)
		if err == nil && open {
			silent = silent || underWay
			continue
		}
		if err == nil {
			// The answer may have cleared the mark.
			var now map[string]string
			if now, err = s.dueRuns(ctx, id); err == nil && now[job] == "" {
				continue
			}
		}
		if err == nil {
			err = s.startJobAgain(ctx, stack, job, due[job])
		}
		if err != nil {
			// Someone planned the stack meanwhile, so nothing was sent.
			silent = silent || unanswered(err) || errors.Is(err, hostdeploy.ErrReviewReplaced)
			why[job] = s.Reason(err)
			log.Printf("stack %s: job %s, which a deploy stopped, was not started again: %s", stack.Name, job, why[job])
		}
	}
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	if len(why) == 0 {
		delete(s.starts.why, id)
	} else {
		s.starts.why[id] = why
	}
	return silent
}

// noAnswer is a failure that says nothing of what was asked, unlike a refusal,
// which is not repeated.
func noAnswer(err error) bool {
	for _, silent := range []error{ErrHostSilent, ErrStartNotConfirmed, hosts.ErrNotConnected, hostdeploy.ErrHostBusy,
		hostdeploy.ErrNotReady, context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, silent) {
			return true
		}
	}
	if errors.As(err, new(*hostdeploy.TimeoutError)) {
		return true
	}
	if agentapi.ReasonOf(err) != agentapi.ReasonUnknown {
		return false
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.Canceled, codes.DeadlineExceeded:
		return true
	}
	return false
}

// dueRuns are the jobs a deploy stopped and nobody started since, each with the
// request that stopped it, or a dash.
func (s *Service) dueRuns(ctx context.Context, id store.StackID) (map[string]string, error) {
	list, err := s.Jobs(ctx, id)
	if err != nil {
		return nil, err
	}
	due := map[string]string{}
	for _, job := range list.Jobs {
		if job.Removed {
			continue
		}
		runs, err := s.JobRuns(ctx, id, job.Name)
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			if run.ReplacementDue && run.Replacement == "" {
				due[job.Name] = cmp.Or(run.StoppedByDeploy, "-")
			}
		}
	}
	return due, nil
}

// startUnanswered asks after an earlier start of job that has no answer. open
// means it still has none, and underWay that the host has it and will have one.
func (s *Service) startUnanswered(ctx context.Context, stack *store.Stack, host, job string) (open, underWay bool, err error) {
	records, err := s.Records(stack.ID)
	if err != nil {
		return false, false, err
	}
	for _, r := range records {
		name, _ := r.Job()
		if r.ActionName() != hostdeploy.ActionJobStart || name != job || !r.Unresolved() {
			continue
		}
		rec, found, err := s.Requests.Refresh(ctx, stack.ID, r.RequestID, host)
		if err != nil {
			return false, false, err
		}
		if rec.Unresolved() {
			return true, found && rec.Outcome != hostdeploy.OutcomeUnknown, nil
		}
	}
	return false, false, nil
}

var ErrStartNotConfirmed = hostdeploy.Named("start_not_confirmed", errors.New("the start has no answer"))

func (s *Service) startJobAgain(ctx context.Context, stack *store.Stack, job, stoppedBy string) error {
	actor := afterDeployActor
	if rec, err := s.Requests.Store.Load(stack.ID, stoppedBy); err == nil && rec.Actor != "" {
		actor = rec.Actor
	}
	out, err := s.automate(ctx, stack.ID, hostdeploy.PlanInput{Actor: actor, Action: hostdeploy.ActionJobStart, Job: job, Deployed: true,
		SendOptions: hostdeploy.SendOptions{AfterDeploy: true}}, nil)
	switch {
	case err != nil:
		return err
	case out.Record == nil || !out.Record.Final():
		return ErrStartNotConfirmed
	case out.Record.Outcome != hostdeploy.OutcomeSucceeded:
		return hostdeploy.Named(cmp.Or(string(out.Record.Reason), "start_failed"), errors.New("the job was not started"))
	}
	return nil
}
