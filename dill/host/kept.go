package host

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// keptTag is a tag this Apply made.
type keptTag struct {
	it                *item
	service, ref      string
	repository        string
	replaced, running string // image IDs
}

// addItem adds a result for something that was not in the plan. a.mu is held.
func (a *applyRun) addItem(res Resource, verb Verb) *item {
	it := &item{res: ResourceResult{Resource: res, Verb: verb, State: ResourceNotAttempted}}
	a.items = append(a.items, it)
	a.byKey[key(res.Kind, res.Name)] = it
	return it
}

// settled ends a step whose state is not simply done. a.mu is held.
func (a *applyRun) settled(it *item, state ResourceState, text string) {
	it.res.State, it.res.Detail = state, text
	a.did.drop(it.res.Resource)
	a.out.emit(EventResourceFinished, a.resource(it), it.res.Verb, "", text)
	a.save()
}

// keepReplaced tags the image of each container that is about to be replaced
// or removed, if it was working: a broken one is not something to go back to.
// It runs before any container is changed.
func (a *applyRun) keepReplaced(ctx context.Context) error {
	if a.h.keepImages == 0 {
		return nil
	}
	for i, change := range a.final.Changes {
		if change.Kind != plan.KindRecreate && change.Kind != plan.KindRemove {
			continue
		}
		live := a.live[i].Live
		if live == nil || live.ImageID == "" {
			continue
		}
		name, running := change.Service, ""
		if change.Kind == plan.KindRemove {
			name = live.SystemLabels["dill.service"]
		} else {
			service := a.ev.cfg.Services[name]
			running = a.resolved[imageKey(service.ImageRef(), service.Platform)]
		}
		if name == "" || strings.TrimPrefix(running, "sha256:") == strings.TrimPrefix(live.ImageID, "sha256:") {
			continue
		}
		var state orchestrator.RunState
		var here string
		err := a.bounded(ctx, func(ctx context.Context) (err error) {
			if state, err = a.engine.RunState(ctx, live.ID); err != nil {
				return err
			}
			here, err = a.engine.LocalImageID(ctx, live.ImageID, "")
			return err
		})
		if err != nil {
			return err
		}
		working := state.Running && !state.Restarting && (state.Health == "" || state.Health == "healthy")
		completed := !state.Running && state.ExitCode == 0 && change.Kind == plan.KindRecreate && ranToCompletion(a.ev.cfg, name, a.live[i].State)
		if !working && !completed {
			continue
		}
		if here == "" {
			a.with(func() {
				if it := a.byKey[key(Container, a.live[i].Name)]; it != nil {
					it.res.Detail = "the replaced image is no longer on the engine and was not kept"
				}
				a.save()
			})
			continue
		}
		repository := orchestrator.KeptRepository(a.stack, name)
		tag := orchestrator.KeptTag(time.Now(), live.ImageID)
		made := keptTag{service: name, repository: repository, ref: repository + ":" + tag, replaced: live.ImageID, running: running}
		var started error
		a.with(func() {
			made.it = a.addItem(Resource{Kind: Image, Name: made.ref, Service: name}, VerbKeep)
			made.it.res.ImageID = live.ImageID
			started = a.start(made.it)
		})
		if started != nil {
			return started
		}
		c, cancel := detached(ctx, changeDeadline)
		err = a.engine.TagImage(c, live.ImageID, repository, tag)
		cancel()
		a.with(func() {
			switch {
			case err == nil:
				a.kept = append(a.kept, made)
				a.settled(made.it, ResourceKept, "")
			case answered(err):
				a.fail(made.it, ReasonEngineError, err)
			default:
				a.unsure(made.it, ReasonEngineUnavailable, err)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// untag removes one of Dill's tags, by name and never forced. An engine that
// keeps the name, as the last one of an image in use, is not a failure, and no
// trouble here fails a request that has done what it was asked.
func (a *applyRun) untag(ctx context.Context, keeper orchestrator.ImageKeeper, it *item, ref, why string) {
	var started error
	a.with(func() {
		it.res.Verb, it.res.State, it.begun = VerbRemove, ResourceNotAttempted, false
		started = a.start(it)
	})
	if started != nil {
		return
	}
	c, cancel := detached(ctx, changeDeadline)
	err := keeper.RemoveImage(c, ref, false)
	cancel()
	a.with(func() {
		if err != nil {
			it.res.Verb = VerbKeep
			a.settled(it, ResourceKept, a.text(err))
			return
		}
		a.settled(it, ResourceDone, why)
	})
}

// tidyKept runs after the deployment, which has closed the engine it was
// given.
func (a *applyRun) tidyKept(ctx context.Context, err error) {
	var started, unsure bool
	a.with(func() { started, unsure = a.started, a.unknown || a.saveErr != nil })
	// A request that was refused changes nothing.
	if !started && err != nil || unsure {
		return
	}
	open, cancel := detached(ctx, changeDeadline)
	engine, cerr := a.h.connect(open)
	cancel()
	if cerr != nil {
		return
	}
	defer engine.Close()
	a.tidySnapshotData(ctx, engine, started && err == nil)
	if a.h.keepImages > 0 {
		a.tidy(ctx, engine, err)
	}
}

// tidySnapshotData settles what is saved after the saves of a request: when it
// succeeded, what expired is marked and what was reviewed is removed.
func (a *applyRun) tidySnapshotData(ctx context.Context, engine orchestrator.Engine, succeeded bool) {
	if succeeded && len(a.ev.cfg.SnapshotServices()) > 0 {
		a.tidySnapshots(ctx, engine)
		a.removeSnapshots(ctx, engine)
	}
	// After the records say what has expired.
	a.tidySnapshotImages(ctx, engine)
}

// tidy keeps what is kept in bounds. When the deployment succeeded, kept images
// beyond the limit go, and all of those of a pruned service. When the previous
// containers were put back, so do the tags made for them. Otherwise everything
// stays.
func (a *applyRun) tidy(ctx context.Context, keeper orchestrator.ImageKeeper, err error) {
	var back *core.RolledBackError
	rolledBack := errors.As(err, &back)
	if err != nil && !rolledBack {
		return
	}
	var pruned []string
	for i, change := range a.final.Changes {
		if change.Kind == plan.KindRemove && a.live[i].Live != nil {
			if name := a.live[i].Live.SystemLabels["dill.service"]; name != "" && a.ev.cfg.Services[name] == nil {
				pruned = append(pruned, name)
			}
		}
	}
	if len(a.kept) == 0 && (rolledBack || len(pruned) == 0) {
		return
	}
	if rolledBack {
		for _, made := range a.kept {
			if slices.Contains(back.Services, made.service) {
				a.untag(ctx, keeper, made.it, made.ref, "the previous container is back")
			}
		}
		return
	}
	c, cancel := detached(ctx, changeDeadline)
	all, lerr := orchestrator.KeptImages(c, keeper, a.stack)
	cancel()
	if lerr != nil {
		return
	}
	of := func(repository string) []orchestrator.KeptImage {
		return slices.DeleteFunc(slices.Clone(all), func(k orchestrator.KeptImage) bool { return k.Repository != repository })
	}
	drop := func(service, ref string) {
		var it *item
		a.with(func() {
			if it = a.byKey[key(Image, ref)]; it == nil {
				it = a.addItem(Resource{Kind: Image, Name: ref, Service: service}, VerbRemove)
			}
		})
		a.untag(ctx, keeper, it, ref, "")
	}
	for _, name := range pruned {
		for _, k := range of(orchestrator.KeptRepository(a.stack, name)) {
			drop(name, k.Ref)
		}
	}
	for _, made := range a.kept {
		if slices.Contains(pruned, made.service) {
			continue
		}
		for _, ref := range orchestrator.TrimKept(of(made.repository), made.running, made.replaced, a.h.keepImages) {
			drop(made.service, ref)
		}
	}
}
