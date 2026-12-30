package host

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
)

// recovering is what a recover does: the containers an interrupted update set
// aside, and those that have their names now.
type recovering struct {
	plan     Plan
	engineID string
	found    []dag.Previous
	live     []liveState
	// kept is what the interrupted update kept of the bound files it changed,
	// and restart the containers that read them and were not set aside.
	kept    *keptRecord
	restart []string
	// moving says that the take-over record has containers that did not end up
	// anywhere yet.
	moving bool
}

// bindRoot is where the files that are put back are.
func (r *recovering) bindRoot() string {
	if r.kept == nil {
		return ""
	}
	return r.kept.BindRoot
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
	if err := h.notMoving(ctx, engine, engineID, stack); err != nil {
		return fail(err)
	}
	out := &recovering{engineID: engineID}
	var err error
	if out.found, err = dag.FindPrevious(ctx, engine, stack); err != nil {
		return fail(err)
	}
	rec, err := takeover.Read(h.stateDir, engineID, stack)
	if err != nil {
		return nil, &Error{Reason: ReasonStateUnavailable, Detail: err.Error()}
	}
	out.found = append(out.found, rec.Previous()...)
	out.moving = len(rec.Moving) > 0
	var gone []dag.Previous
	if out.found, gone, err = dag.SplitGone(ctx, engine, out.found); err != nil {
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
	if out.kept, err = h.readKept(stack); err != nil {
		return nil, err
	}
	type reviewed struct{ Name, Service, ID, Verb string }
	var items []reviewed
	changes := []Change{}
	// The files first, as they are put back first.
	var files []reviewed
	if out.kept != nil {
		for _, f := range out.kept.Files {
			verb, why := VerbRestore, "as it was before the interrupted update"
			switch {
			case request.Recover == RecoverCurrent:
				verb, why = VerbKeep, "stays as the interrupted update left it"
			case f.Blob == "":
				verb, why = VerbRemove, "the interrupted update created it"
			}
			changes = append(changes, Change{Resource: Resource{Kind: File, Name: f.Rel}, Verb: verb, Detail: why})
			files = append(files, reviewed{Name: f.Rel, ID: out.kept.RequestID, Verb: string(verb)})
		}
	}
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
	for _, p := range gone {
		changes = append(changes, Change{Resource: Resource{Kind: Container, Name: p.Name, Service: p.Service}, Verb: VerbKeep,
			Detail: "removed since the take-over began: there is nothing to put back"})
		items = append(items, reviewed{p.Name, p.Service, p.ID, "gone"})
	}
	for _, p := range out.found {
		if p.Taken != nil {
			// By its ID: the take-over may have ended before it was renamed.
			live, err := engine.InspectConfig(ctx, p.ID)
			if err != nil {
				return fail(err)
			}
			id, err := orchestrator.OwnedID(ctx, engine, p.Taken.New, stack, p.Service)
			if err != nil && !errors.Is(err, orchestrator.ErrOwnershipConflict) {
				return fail(err)
			}
			if id == "" && request.Recover == RecoverCurrent {
				return nil, &Error{Reason: ReasonInvalidRequest, Detail: "service " + p.Service + " has no current container to keep: recover the previous ones"}
			}
			// A taken over one is never removed.
			verb := previous
			if request.Recover == RecoverCurrent {
				verb = VerbKeep
			}
			add(orchestrator.TakenName(p.Name), p.Service, verb, live)
			continue // what was made for it is listed with all that was made
		}
		if p.Made {
			live, err := engine.InspectConfig(ctx, p.Name)
			if errors.Is(err, orchestrator.ErrNotFound) {
				continue // not created, or removed already
			}
			if err != nil {
				return fail(err)
			}
			// What else has its name is not the take-over's.
			if orchestrator.CheckOwnership(p.Name, stack, p.Service, live) != nil {
				continue
			}
			add(p.Name, p.Service, current, live)
			continue
		}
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
	// A container that was not set aside may have read the new files.
	if out.kept != nil && request.Recover != RecoverCurrent {
		for _, service := range slices.Sorted(maps.Keys(out.kept.Containers)) {
			name := out.kept.Containers[service]
			if slices.ContainsFunc(out.found, func(p dag.Previous) bool { return p.Name == name }) {
				continue
			}
			id, err := orchestrator.OwnedID(ctx, engine, name, stack, service)
			if err != nil {
				return fail(err)
			}
			if id == "" {
				continue
			}
			status, err := engine.ServiceStatus(ctx, id)
			if err != nil {
				return fail(err)
			}
			if status == nil || status.State == "" {
				return fail(errors.New("the engine gave no state of " + name))
			}
			if status.State != "running" && status.State != "restarting" && status.State != "paused" {
				continue // it reads the files when it is started
			}
			live, err := engine.InspectConfig(ctx, id)
			if err != nil {
				return fail(err)
			}
			add(name, service, VerbRestart, live)
			changes[len(changes)-1].Detail = "it reads the files that are put back"
			out.restart = append(out.restart, id)
		}
	}
	out.plan = Plan{Stack: stack, Action: Recover, Changes: changes, Hooks: []Hook{}}
	review := marshal(struct {
		Request    Request
		Stack      string
		Engine     string
		Containers []reviewed
		Files      []reviewed `json:",omitempty"`
	}{request, stack, engineID, items, files})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	out.plan.Digest = h.state.Sign(review)
	if err := h.planRuns(ctx, engine, engineID, stack, &out.plan, nil, out.bindRoot()); err != nil {
		return fail(err)
	}
	return out, nil
}

// runRecover is Apply of a recover. It takes the locks start takes, the
// secrets lock included: a container that is put back can mount secret files.
func (a *applyRun) runRecover(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	if err := checkRecover(r); err != nil {
		return a.finish(ctx, err)
	}
	a.ev = &evaluated{request: r, stack: a.stack, values: config.KnownValues(nil, nil)}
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
	runs, err := a.holdRuns(ctx, found.plan, found.bindRoot())
	if err != nil {
		return a.finish(ctx, err)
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
	if err := a.stopRuns(ctx, runs); err != nil {
		return a.finish(ctx, err)
	}
	return a.finish(ctx, a.recoverFiles(ctx, found))
}

// recoverFiles settles the bound files with the containers. For the previous
// ones the files go back first, so that no container starts on the wrong ones,
// and nothing else is done if they cannot. What was kept is forgotten only once
// the containers are settled too.
func (a *applyRun) recoverFiles(ctx context.Context, found *recovering) error {
	current := a.req.Request.Recover == RecoverCurrent
	file := func(rel string) *item { return a.byKey[key(File, rel)] }
	if found.kept != nil && !current {
		a.with(func() {
			for _, f := range found.kept.Files {
				a.begin(file(f.Rel))
			}
			a.save()
		})
		// The record stays until the containers are settled.
		rec := *found.kept
		back, err := a.h.restoreKeptFiles(&rec)
		a.with(func() {
			for _, f := range found.kept.Files {
				if it := file(f.Rel); err == nil {
					it.res.Detail = cmp.Or(back[f.Rel], "it was as before the update already")
					a.done(it)
				} else if back[f.Rel] == "" {
					a.fail(it, ReasonBindConflict, err)
				}
			}
		})
		if err != nil {
			return &Error{Reason: ReasonBindConflict, Detail: a.text(err)}
		}
	}
	if err := a.recoverAll(ctx, found.found); err != nil {
		return err
	}
	if err := a.restartAll(ctx, found.restart); err != nil {
		return err
	}
	// Also with every old container removed by hand, the record has to be settled.
	if found.moving {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := takeover.Settle(c, a.engine, a.h.stateDir, a.engineID, a.stack, current); err != nil {
			return &Error{Reason: ReasonStateUnavailable, Detail: a.text(err)}
		}
	}
	if found.kept != nil {
		if err := a.h.dropKept(a.stack); err != nil {
			return err
		}
	}
	return nil
}

// restartAll restarts the containers that were running on the files of the
// interrupted update.
func (a *applyRun) restartAll(ctx context.Context, ids []string) error {
	c, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	engine := a.wrap(a.engine)
	var errs []error
	for _, id := range ids {
		err := engine.StopService(c, id)
		if err == nil {
			err = engine.StartExisting(c, id)
		}
		a.with(func() {
			if it := a.byKey[key(Container, a.known[id])]; err == nil {
				a.done(it)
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
		it := &item{res: ResourceResult{Resource: change.Resource, Verb: change.Verb, State: ResourceNotAttempted}}
		if change.Verb == VerbKeep {
			it.res.State = ResourceKept
		}
		a.items = append(a.items, it)
		a.byKey[key(change.Resource.Kind, change.Resource.Name)] = it
		if change.Container != nil {
			it.res.ContainerID, it.res.ImageID = change.Container.ID, change.Container.ImageID
			a.known[change.Container.ID] = change.Resource.Name
		}
	}
}

// recoverAll settles one service after another. One that fails does not keep
// the others from being settled; a step whose result is not known does.
func (a *applyRun) recoverAll(ctx context.Context, found []dag.Previous) error {
	c, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	engine := a.wrap(a.engine)
	current := a.req.Request.Recover == RecoverCurrent
	// A take-over goes back as one: no old container starts while any new one
	// is still there.
	var groups [][]dag.Previous
	for _, p := range found {
		groups = append(groups, []dag.Previous{p})
	}
	if slices.ContainsFunc(found, func(p dag.Previous) bool { return p.Taken != nil }) {
		groups = [][]dag.Previous{found}
	}
	var errs []error
	for _, group := range groups {
		err := dag.RecoverUpdate(c, engine, a.stack, group, current)
		a.with(func() {
			for _, p := range group {
				names := []string{orchestrator.PreviousName(p.Name, p.Running), p.Name}
				switch {
				case p.Taken != nil:
					names = []string{orchestrator.TakenName(p.Name)}
				case p.Made:
					names = []string{p.Name}
				}
				for _, name := range names {
					it := a.byKey[key(Container, name)]
					if it == nil {
						continue
					}
					// A replacement that was removed is, whatever came after.
					if _, there := a.known[it.res.ContainerID]; err == nil || it.res.Verb == VerbRemove && !there {
						a.done(it)
					}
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
