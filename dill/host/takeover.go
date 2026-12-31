package host

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
)

// Held is a container Dill did not make that holds a service of the stack. A
// request takes it over by naming its ID in [Request.TakeOver].
type Held struct {
	ID, Name, Service string
	Project           string // its Compose project, if it has one
	Running           bool
	// Refused says why it cannot be taken over, or is empty.
	Refused string
	Image   string
	// Data are the volumes and folders it writes, each as "volume x at /y".
	Data []string
}

// KeptContainer is one a take-over left stopped. It is not removed until
// someone asks.
type KeptContainer struct {
	ID, Name, Service string // the name it had
	KeptAs            string // the name it has now
	Running           bool   // someone started it again
	Restart           string // the restart policy it had
}

// CheckTakeOver is why a container cannot be taken over. It reports only a
// failure.
const CheckTakeOver = "take_over"

// findHeld looks for the containers that hold services of the stack and are not
// Dill's, and settles which of them the request takes over. It refuses a stack
// whose last take-over did not end, and one that would run beside such a
// container.
func (h *Host) findHeld(ctx context.Context, ev *evaluated) error {
	if ev.request.Draft {
		return nil
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(ctx, ev.timeout())
	defer cancel()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return err
	}
	rec, err := takeover.Read(h.stateDir, engineID, ev.stack)
	if err != nil {
		return &Error{Reason: ReasonStateUnavailable, Detail: err.Error()}
	}
	if len(rec.Moving) > 0 {
		return planError(ctx, takeover.Interrupted, ev.values)
	}
	scope := h.takeOverScope(ev)
	ev.held, err = takeover.Find(ctx, engine, scope)
	if err != nil {
		return planError(ctx, err, ev.values)
	}
	if len(ev.request.TakeOver) == 0 {
		return ev.refuseBeside()
	}
	ev.taken, err = takeover.Choose(ev.held, ev.request.TakeOver)
	var refused *takeover.Refused
	switch {
	case errors.As(err, &refused):
		failed := &Error{Reason: ReasonCheckFailed, Held: ev.heldList()}
		for _, c := range ev.held {
			if c.Refused != "" {
				failed.Checks = append(failed.Checks, Check{ID: CheckTakeOver, Status: CheckFail,
					Resource: Resource{Kind: Container, Name: c.Name, Service: c.Service}, Detail: detail(c.Refused, ev.values)})
			}
		}
		return failed
	case err != nil:
		return &Error{Reason: ReasonReviewChanged, Detail: detail(err.Error(), ev.values), Held: ev.heldList()}
	}
	if ev.made, err = scope.Made(ctx, engine); err != nil {
		return planError(ctx, err, ev.values)
	}
	return nil
}

func (h *Host) takeOverScope(ev *evaluated) takeover.Scope {
	return takeover.Scope{Stack: ev.stack, Config: ev.cfg, Services: ev.request.Services, NoDeps: ev.request.NoDeps,
		Own: h.own, Timeout: ev.timeout()}
}

// refuseBeside refuses an Up that does not take over what runs and holds a
// service: the two would run at once.
func (ev *evaluated) refuseBeside() error {
	var checks []Check
	for _, c := range ev.held {
		if why := c.Beside(); why != "" {
			checks = append(checks, Check{ID: CheckTakeOver, Status: CheckFail,
				Resource: Resource{Kind: Container, Name: c.Name, Service: c.Service}, Detail: detail(why, ev.values)})
		}
	}
	if len(checks) == 0 {
		return nil
	}
	return &Error{Reason: ReasonCheckFailed, Checks: checks, Held: ev.heldList()}
}

func (ev *evaluated) heldList() []Held {
	var out []Held
	for _, c := range ev.held {
		out = append(out, Held{ID: c.ID, Name: c.Name, Service: c.Service, Project: c.Project, Running: c.Running, Refused: c.Refused,
			Image: c.Image, Data: c.Data})
	}
	return out
}

// withHeld puts on a refusal what could be taken over, so that it can be
// offered.
func (ev *evaluated) withHeld(err error) error {
	var failure *Error
	if len(ev.held) == 0 || !errors.As(err, &failure) {
		return err
	}
	out := *failure
	out.Held = ev.heldList()
	return &out
}

// rollback says whether the request puts containers back when it fails.
func (ev *evaluated) rollback() bool { return ev.request.Rollback || len(ev.taken) > 0 }

// takes says that the request takes over a container of the service.
func (ev *evaluated) takes(service string) bool {
	return ev != nil && slices.ContainsFunc(ev.taken, func(t core.Taken) bool { return t.Service == service })
}

// planning is the engine as the plan of a take-over reads it.
func (ev *evaluated) planning(engine orchestrator.Engine) orchestrator.Engine {
	if len(ev.taken) == 0 {
		return engine
	}
	ids := map[string]bool{}
	for _, t := range ev.taken {
		ids[t.ID] = true
	}
	return orchestrator.Hiding{Engine: engine, IDs: ids}
}

// beginTakeOver is the last thing before the first change: what holds the
// services must still be what was reviewed, and then it is recorded.
func (a *applyRun) beginTakeOver(ctx context.Context) error {
	if len(a.ev.taken) == 0 {
		return nil
	}
	var found []takeover.Container
	var made []core.Made
	scope := a.h.takeOverScope(a.ev)
	err := a.bounded(ctx, func(ctx context.Context) (err error) {
		if found, err = takeover.Find(ctx, a.engine, scope); err == nil {
			made, err = scope.Made(ctx, a.engine)
		}
		return err
	})
	if err != nil {
		return err
	}
	refuse := func(reason Reason, why string) error {
		a.with(func() { a.reason = reason })
		return &Error{Reason: reason, Detail: why}
	}
	now, err := takeover.Choose(found, a.ev.request.TakeOver)
	if err != nil || !slices.Equal(now, a.ev.taken) || !slices.Equal(made, a.ev.made) {
		return refuse(ReasonReviewChanged, "the containers to take over changed")
	}
	if err := takeover.Begin(a.h.stateDir, a.engineID, a.stack, a.req.RequestID, a.ev.taken, a.ev.made); err != nil {
		return refuse(ReasonStateUnavailable, a.text(err))
	}
	a.recorded = true
	return nil
}

// settleTakeOver notes what became of the containers that were being taken
// over. err is what the deployment returned.
func (a *applyRun) settleTakeOver(ctx context.Context, err error) {
	if !a.recorded {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	engine, cerr := a.h.connect(ctx)
	if cerr != nil {
		a.with(func() { a.where = map[string]string{} })
		return // the record stays: a recover settles it
	}
	defer engine.Close()
	where := map[string]string{}
	for _, t := range a.ev.taken {
		where[t.ID] = whereIs(ctx, engine, t.ID, t.Name)
	}
	a.with(func() { a.where = where })
	var incomplete *core.RollbackError
	if errors.As(err, &incomplete) {
		return
	}
	if serr := takeover.Settle(ctx, engine, a.h.stateDir, a.engineID, a.stack, err == nil); serr != nil {
		logger.Error("could not settle the record of a take-over", "stack", a.stack, "err", serr)
	}
}

// whereIs says what a container that was to be taken over is now.
func whereIs(ctx context.Context, engine orchestrator.Engine, id, name string) string {
	const unknown = "what became of it is not known: look for "
	as := name
	live, err := engine.InspectConfig(ctx, name)
	if err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
		return unknown + name + " and " + orchestrator.TakenName(name)
	}
	if err != nil || live.ID != id {
		as = orchestrator.TakenName(name)
		if live, err = engine.InspectConfig(ctx, as); err != nil || live.ID != id {
			return unknown + name + " and " + orchestrator.TakenName(name)
		}
	}
	state := "state not known"
	if status, err := engine.ServiceStatus(ctx, id); err == nil && status != nil && status.State != "" {
		state = status.State
	}
	return "it is " + as + ", " + state
}

// movedAway says that the stack is marked here as moved to another host. The
// containers kept of it are not those of a stack that is yet to start here under
// its name.
func (h *Host) movedAway(ctx context.Context, engine orchestrator.Engine, engineID, stack string) (bool, error) {
	record, err := h.readMove(engineID, stack)
	if err != nil {
		return false, err
	}
	if record.blocks() {
		return record.Role == MoveSource, nil
	}
	mark, err := orchestrator.ReadMoveMark(ctx, engine, stack)
	if err != nil {
		return false, &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), nil)}
	}
	return mark != nil && mark.Role == string(MoveSource), nil
}

// KeptContainers lists the containers that take-overs of the stack left
// stopped and are still there. While the stack is marked as moved to another
// host, there are none.
func (h *Host) KeptContainers(ctx context.Context, stack string) ([]KeptContainer, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, err
	}
	if away, err := h.movedAway(ctx, engine, engineID, stack); away || err != nil {
		return nil, err
	}
	kept, err := takeover.ListKept(ctx, engine, h.stateDir, engineID, stack)
	if err != nil {
		return nil, keptError(err)
	}
	var out []KeptContainer
	for _, k := range kept {
		out = append(out, KeptContainer{ID: k.ID, Name: k.Name, Service: k.Service, KeptAs: orchestrator.TakenName(k.Name), Running: k.Running, Restart: k.Restart})
	}
	return out, nil
}

// RemoveKept removes the kept containers of the stack with these IDs: the
// containers only, never a volume, network or image. One that runs stays, and
// is an error. It returns the names of those removed, also beside an error.
func (h *Host) RemoveKept(ctx context.Context, stack string, ids []string) ([]string, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lock, err := h.state.WaitStack(wait, engineID, stack, nil)
	if err != nil {
		return nil, &Error{Reason: ReasonStackBusy}
	}
	defer lock.Release()
	if away, err := h.movedAway(ctx, engine, engineID, stack); away || err != nil {
		return nil, err
	}
	removed, err := takeover.RemoveKept(ctx, engine, h.stateDir, engineID, stack, ids)
	if err != nil {
		return removed, keptError(err)
	}
	return removed, nil
}

func keptError(err error) error {
	if errors.Is(err, takeover.ErrUnreadable) {
		return &Error{Reason: ReasonStateUnavailable, Detail: err.Error()}
	}
	return &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), nil)}
}
