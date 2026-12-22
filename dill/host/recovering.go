package host

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// recovering is what a recover does: the containers an interrupted update set
// aside, and those that have their names now.
type recovering struct {
	plan     Plan
	engineID string
	found    []dag.Previous
	live     []liveState
}

// checkRecover refuses fields that recover does not have.
func checkRecover(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Action != Recover:
		return &Error{Reason: ReasonInternal}
	case r.Stack == "":
		return refuse("Stack is required")
	case r.Recover != RecoverPrevious && r.Recover != RecoverCurrent:
		return refuse("recover needs a choice: previous or current")
	case r.Recipe != nil:
		return refuse("recover takes no recipe: it acts on the containers that are there")
	case len(r.Services) > 0 || r.NoDeps || r.JobName != "" || r.RetryJob || r.Prune || r.ForceRecreate || r.AllowPrivileged || r.Rollback || r.ForceImageRemoval || r.DeleteVolumes || r.AllowBrokerRemoval || r.Pull != PullAsConfigured:
		return refuse("a field does not apply to recover")
	case r.Timeout < 0:
		return refuse("negative timeout")
	}
	return nil
}

// prepareRecover plans a recover and changes nothing.
func (h *Host) prepareRecover(ctx context.Context, request Request) (*recovering, error) {
	if err := checkRecover(request); err != nil {
		return nil, err
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, err
	}
	return h.observeRecover(ctx, request, engine, engineID)
}

// observeRecover reads what a recover would act on. Apply reads it again under
// the locks, and the two must have the same digest.
func (h *Host) observeRecover(ctx context.Context, request Request, engine orchestrator.Engine, engineID string) (*recovering, error) {
	stack := request.Stack
	fail := func(err error) (*recovering, error) { return nil, planError(ctx, err, nil) }
	if err := orchestrator.RejectBrokerStack(ctx, engine, stack); err != nil {
		return fail(err)
	}
	out := &recovering{engineID: engineID}
	var err error
	if out.found, err = dag.FindPrevious(ctx, engine, stack); err != nil {
		return fail(err)
	}
	// Putting a container back starts it, and there is no recipe to say which
	// services save their data.
	if request.Recover != RecoverCurrent {
		var services []string
		for _, p := range out.found {
			services = append(services, p.Service)
		}
		left, err := h.leftovers(ctx, engine, engineID, stack, services)
		if err != nil {
			return fail(err)
		}
		if err := blocking(left, stack); err != nil {
			return fail(err)
		}
	}
	type reviewed struct{ Name, Service, ID, Verb string }
	var items []reviewed
	changes := []Change{}
	add := func(name, service string, verb Verb, live *orchestrator.LiveConfig) {
		changes = append(changes, Change{
			Resource:  Resource{Kind: Container, Name: name, Service: service},
			Verb:      verb,
			Container: &ContainerInfo{ID: live.ID, Image: live.Image, ImageID: live.ImageID, Created: live.Created},
		})
		items = append(items, reviewed{name, service, live.ID, string(verb)})
		out.live = append(out.live, liveState{Name: name, Live: live})
	}
	previous, current := VerbRestore, VerbRemove
	if request.Recover == RecoverCurrent {
		previous, current = VerbRemove, VerbKeep
	}
	for _, p := range out.found {
		aside := orchestrator.PreviousName(p.Name, p.Running)
		live, err := engine.InspectConfig(ctx, aside)
		if err != nil {
			return fail(err)
		}
		if live.ID != p.ID {
			return nil, &Error{Reason: ReasonReviewChanged, Detail: "the containers changed while they were read"}
		}
		add(aside, p.Service, previous, live)
		id, err := orchestrator.OwnedID(ctx, engine, p.Name, stack, p.Service)
		if err != nil {
			return fail(err)
		}
		if id == "" {
			if request.Recover == RecoverCurrent {
				return nil, &Error{Reason: ReasonInvalidRequest, Detail: "service " + p.Service + " has no current container to keep: recover the previous ones"}
			}
			continue
		}
		if live, err = engine.InspectConfig(ctx, id); err != nil {
			return fail(err)
		}
		add(p.Name, p.Service, current, live)
	}
	out.plan = Plan{Stack: stack, Action: Recover, Changes: changes, Hooks: []Hook{}}
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Containers []reviewed
	}{request, stack, engineID, items})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	return out, nil
}

// runRecover is Apply of a recover. It takes the locks start takes, the
// secrets lock included: a container that is put back can mount secret files.
func (a *applyRun) runRecover(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	if err := checkRecover(r); err != nil {
		return a.finish(ctx, err)
	}
	a.ev = &evaluated{request: r, stack: a.stack, values: knownValues(nil, nil)}
	probe, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	engineID, daemonID, err := h.identifyDaemon(ctx, probe)
	if err == nil {
		err = h.markOn(ctx, probe) // as for up, before the stack's lock
	}
	probe.Close()
	if err != nil {
		return a.finish(ctx, err)
	}
	if err := a.pending.SetEngine(engineID); err != nil {
		return a.finish(ctx, journalError(err))
	}
	if err := a.pending.Lock(ctx); err != nil {
		return a.finish(ctx, journalError(err))
	}
	if err := a.holdQualified(ctx, daemonID); err != nil {
		return a.finish(ctx, err)
	}
	defer a.release()
	unlock, err := h.state.LockSecrets(a.stack)
	if err != nil {
		return a.finish(ctx, journalError(err))
	}
	defer unlock()
	if applyHook != nil {
		applyHook("locked")
	}

	ctx, a.stop = context.WithCancel(ctx)
	defer a.stop()
	a.timeout = a.ev.timeout()
	engine, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	defer engine.Close()
	a.engine, a.engineID = engine, engineID
	var found *recovering
	err = a.bounded(ctx, func(ctx context.Context) (err error) {
		found, err = h.observeRecover(ctx, r, engine, engineID)
		return err
	})
	if err != nil {
		return a.finish(ctx, err)
	}
	if found.plan.Digest != a.req.Digest {
		return a.finish(ctx, &Error{Reason: ReasonReviewChanged})
	}
	if applyHook != nil {
		applyHook("gated")
	}
	// Putting a container back starts it.
	if r.Recover != RecoverCurrent {
		var services []string
		for _, p := range found.found {
			services = append(services, p.Service)
		}
		if err := a.clearLeftovers(ctx, engine, services, clearing{}); err != nil {
			return a.finish(ctx, err)
		}
	}
	a.with(func() { a.buildRecover(found) })
	if err := a.pending.Start(); err != nil {
		return a.finish(ctx, journalError(err))
	}
	a.with(func() {
		a.started = true
		a.readUntil = time.Now().Add(a.timeout)
	})
	a.out.emit(EventOperationStarted, nil, "", "", "")
	a.with(a.save)
	if applyHook != nil {
		applyHook("started")
	}
	return a.finish(ctx, a.recoverAll(ctx, found.found))
}

// buildRecover lists what the request does. a.mu is held.
func (a *applyRun) buildRecover(found *recovering) {
	a.byKey = map[string]*item{}
	a.byService = map[string]*item{}
	a.known = map[string]string{}
	a.jobIDs = map[string]string{}
	a.created = map[string]bool{}
	if applyHook != nil {
		applyHook("build")
	}
	a.live = found.live // for how long each may take to stop
	for _, change := range found.plan.Changes {
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted,
			ContainerID: change.Container.ID, ImageID: change.Container.ImageID}}
		if change.Verb == VerbKeep {
			it.res.State = ResourceKept
		}
		a.items = append(a.items, it)
		a.byKey[key(Container, change.Resource.Name)] = it
		a.known[change.Container.ID] = change.Resource.Name
	}
}

// recoverAll settles one service after another. One that fails does not keep
// the others from being settled; a step whose result is not known does.
func (a *applyRun) recoverAll(ctx context.Context, found []dag.Previous) error {
	c, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	engine := a.wrap(a.engine)
	if a.wrapErr != nil {
		return a.wrapErr
	}
	var errs []error
	for _, p := range found {
		err := dag.RecoverUpdate(c, engine, a.stack, []dag.Previous{p}, a.req.Request.Recover == RecoverCurrent)
		a.with(func() {
			for _, name := range []string{orchestrator.PreviousName(p.Name, p.Running), p.Name} {
				it := a.byKey[key(Container, name)]
				if it == nil {
					continue
				}
				// A replacement that was removed is, whatever came after.
				if _, there := a.known[it.res.ContainerID]; err == nil || it.res.Verb == VerbRemove && !there {
					a.done(it)
				}
			}
		})
		if err != nil {
			errs = append(errs, err)
		}
		if a.halted() || c.Err() != nil {
			break
		}
	}
	return errors.Join(errs...)
}
