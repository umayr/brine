package server

// Stop all and Bring back make each stack of a host its ordinary stop, and the
// start of what that stopped, as runs of the routines engine.

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
)

// Why Bring back leaves a stack that Stop all stopped.
const (
	changedSince = "changed_since" // started or stopped since, which stays
	runsAlready  = "running"
)

// maintained reports whether the stack is stopped for maintenance: Stop all
// stopped it, and nothing has started or stopped it since. Everything that acts
// by itself asks this and leaves such a stack alone. What cannot be read counts
// as a yes.
func (s *Server) maintained(st *store.Stack) bool {
	m, held := s.routines.Held(webhookStackID(st))
	if !held {
		return false
	}
	host, ok := s.deploys.Host(st)
	if !ok {
		return false // nothing of it can be started
	}
	switch read, err := s.deploys.Facts(st, host); {
	case err != nil:
		return true
	case !read.Stops.Any():
		return false
	case m.Since == "":
		return true
	}
	changed, err := s.deploys.StartedOrStopped(st, m.Since, m.SinceAt)
	return err != nil || !changed
}

func (r routineDoes) Maintain(ctx context.Context, who routines.Person, on string, m routines.Target, it routines.Item, sent func(routines.Item) bool) routines.Item {
	start := it.Action == routines.Start
	st, host, ok := r.member(m)
	var now string
	if ok {
		now, ok = r.s.deploys.Host(st)
	}
	// One that is gone, or deploys elsewhere by now, is not the host's to stop
	// or to start.
	if !ok || now != on {
		if start {
			return as(it, routines.Skipped, "stack_gone")
		}
		return refusedItem(it, "stack_gone")
	}
	it.Stack, it.Host = st.Name, host
	if !r.awaitHost(on, func() bool { return sent(it) }) {
		return as(it, routines.NotRun, "")
	}
	ctx, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
	defer cancel()
	if start {
		if state, why := r.toStart(ctx, on, st, m); state != routines.Running {
			return as(it, state, why)
		}
	}
	done := r.audit(who, it, st)
	out := r.stopOrStart(ctx, who, st, m, it, sent)
	done(out.State != routines.Refused && out.State != routines.Waiting && out.State != routines.NotRun)
	return out
}

// toStart is Running where what Stop all stopped is to be started, and else how
// the item ends and why. A state that cannot be read starts nothing.
func (r routineDoes) toStart(ctx context.Context, on string, st *store.Stack, m routines.Target) (routines.State, string) {
	// Never sent, so there is nothing that Stop all stopped.
	if m.Since == "" {
		return routines.Skipped, runsAlready
	}
	changed, err := r.s.deploys.StartedOrStopped(st, m.Since, m.SinceAt)
	switch {
	case err != nil:
		return routines.Refused, "state_unknown"
	case changed:
		return routines.Skipped, changedSince
	}
	read, err := r.s.deploys.Containers(ctx, on)
	if err != nil {
		return routines.Refused, "state_unknown"
	}
	running, all := deploys.Running(st.Name, read[st.Name])
	down := slices.ContainsFunc(m.Services, func(service string) bool { return !slices.Contains(running, service) })
	if len(m.Services) == 0 {
		down = len(running) == 0 || !all
	}
	if !down {
		return routines.Skipped, runsAlready
	}
	return routines.Running, ""
}

// stopOrStart plans the request and sends it, as the stack's own button does,
// and asks a host that is not ready again, as one may not be just after it
// started.
func (r routineDoes) stopOrStart(ctx context.Context, who routines.Person, st *store.Stack, m routines.Target, it routines.Item, sent func(routines.Item) bool) routines.Item {
	action := deployAction(it.Action)
	beside := hostdeploy.Beside(ctx) // a person's open review stays
	plan := func() (*hostdeploy.Record, error) {
		if action == hostdeploy.ActionStart {
			return r.s.deploys.PlanStart(beside, st.ID, who.Name, m.Services, m.Waiting)
		}
		review, err := r.s.deploys.PlanStep(beside, st.ID, who.Name, action)
		return review.Record, err
	}
	unplan := func() {
		if it.RequestID != "" {
			r.s.deploys.Discard(st.ID, it.RequestID)
			it.RequestID = ""
		}
	}
	answer, err := askAgain(ctx, hostPause, func() (hostdeploy.AutomateResult, error) {
		unplan() // that of the try before, which was not sent
		if !sent(it) {
			return hostdeploy.AutomateResult{}, errNotToBeSent
		}
		rec, err := plan()
		if err != nil {
			return hostdeploy.AutomateResult{}, err
		}
		it.RequestID = rec.RequestID
		if !sent(it) {
			unplan()
			return hostdeploy.AutomateResult{}, errNotToBeSent
		}
		return r.s.deploys.ApplyStep(ctx, st.ID, who.Name, action, it.RequestID)
	})
	if errors.Is(err, errNotToBeSent) {
		return as(it, routines.NotRun, "")
	}
	out := r.stepEnded(ctx, st, it, answer, err)
	if out.State == routines.Succeeded || out.State == routines.Running {
		return out
	}
	// One that was declined changed nothing. It says who said not now, or else
	// why in the host's words.
	if last, err := r.s.deploys.Requests.Store.Load(st.ID, out.RequestID); err == nil && last.Outcome == hostdeploy.OutcomeDeclined {
		out.State, out.Words = routines.Refused, cmp.Or(out.Words, hostdeploy.ResultOf(last).GetDetail())
	}
	return out
}
