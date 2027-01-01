package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// defaultTimeout bounds waiting for health and jobs when the request sets none,
// as the CLI's default does.
const defaultTimeout = 5 * time.Minute

// applyHook lets a test stop Apply at a named point.
var applyHook func(point string)

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Apply runs a reviewed request and returns when it has ended.
//
// The error is nil only when the outcome is succeeded. Otherwise it is an
// [*Error] with the same reason as the Result, and the Result is still filled
// in. If the request could not be journaled, the reason is
// [ReasonStateUnavailable] and nothing ran.
//
// Repeating a recorded RequestID with the same request runs nothing and returns
// its current record, which may still be [OutcomeRunning].
//
// events may be nil. It is called from one goroutine, in Seq order. It never
// holds up the operation: a callback that falls behind misses events, which
// shows as a gap in Seq. A panic in it is recovered and logged. Apply waits
// for the last call to return.
func (h *Host) Apply(ctx context.Context, request ApplyRequest, events func(Event)) (res Result, err error) {
	r := request.Request
	_, apply, known := actionSteps(r.Action)
	switch {
	case !requestIDPattern.MatchString(request.RequestID):
		return Result{}, &Error{Reason: ReasonInvalidRequest, Detail: "RequestID is 32 lowercase hexadecimal characters"}
	case !known:
		return Result{}, errUnknownAction()
	case r.Stack == "" || request.Digest == "":
		return Result{}, &Error{Reason: ReasonInvalidRequest, Detail: "Stack and Digest are required"}
	case r.Draft:
		return Result{}, &Error{Reason: ReasonInvalidRequest, Detail: "a draft is planned and never applied"}
	}
	if err := checkShip(r); err != nil {
		return Result{}, err
	}
	if err := checkLogins(request.Logins); err != nil {
		return Result{}, err
	}
	if err := checkStopRuns(request.StopRuns); err != nil {
		return Result{}, err
	}
	if err := checkStopAnyway(request.StopAnyway); err != nil {
		return Result{}, err
	}
	if err := checkAsked(request); err != nil {
		return Result{}, err
	}
	fingerprint := marshal(struct {
		Request Request
		Digest  string
	}{r, request.Digest})
	if fingerprint == nil {
		return Result{}, &Error{Reason: ReasonInternal}
	}
	pending, record, err := h.state.Admit(ctx, request.RequestID, h.state.Sign(fingerprint), "", r.Stack, string(r.Action))
	if err != nil {
		return Result{}, journalError(err)
	}
	if pending == nil {
		res, err := result(record, nil)
		if err != nil {
			return res, err
		}
		return res, recordedError(res)
	}
	defer pending.Close()
	a := &applyRun{h: h, req: request, pending: pending, out: newEmitter(request.RequestID, events), stack: r.Stack}
	defer a.out.close()
	a.with(func() { a.did.enter(StepChecking, Resource{}) })
	h.live.Store(request.RequestID, a)
	defer h.live.Delete(request.RequestID)
	// No image is removed by hand while this may need it.
	images, err := h.state.ShareImages(ctx, func() {
		a.out.emit(EventResourceWaiting, nil, "", "", "Waiting for an image removal to finish")
	})
	if err != nil {
		return a.finish(ctx, journalError(err))
	}
	defer images()
	defer func() {
		// A panic unwinds the action's own defers first, so the qualified
		// journal's lock and the secrets lock are already released when it is
		// recorded here; the request's own lock and the stack's are held until
		// Close. That is harmless: Deploy recovers the panics of its goroutines,
		// and a panic outside them comes before Start, so the outcome is
		// declined. Its value is neither kept nor logged: it can hold
		// configuration.
		if value := recover(); value != nil {
			logger.Error("recovered a panic", "id", request.RequestID, "stack", a.stack, "type", fmt.Sprintf("%T", value), "trace", string(debug.Stack()))
			res, err = a.finish(ctx, &dag.PanicError{})
		}
	}()
	res, err = apply(a, h.recordedJobs(a.notingRange(ctx), func() string { return a.engineID }, a.stack))
	if res.Outcome == OutcomeSucceeded && a.ev != nil {
		a.noteCommands()
	}
	// Only an up of the whole stack, or its teardown, lets go of what earlier
	// recipes named. Failing to keeps more.
	switch {
	case res.Outcome != OutcomeSucceeded || a.ev == nil:
	case r.Action == Up && len(r.Services) == 0:
		_ = h.state.NoteImages(context.WithoutCancel(ctx), a.stack, a.ev.cfg.ImageRefs(), true)
	case r.Action == Teardown:
		_ = h.state.NoteImages(context.WithoutCancel(ctx), a.stack, nil, true)
	}
	return res, err
}

// recordedError is the error a recorded result is returned with.
func recordedError(res Result) error {
	if res.Outcome == OutcomeSucceeded || res.Outcome == OutcomeRunning {
		return nil
	}
	return &Error{Reason: res.Reason, Detail: firstDetail(res)}
}

func firstDetail(res Result) string {
	// Both are of declined requests, whose resources are the failed checks.
	if res.Reason == ReasonCheckFailed || res.Reason == ReasonDataUnknown {
		var failed []string
		for _, item := range res.Resources {
			failed = append(failed, item.Detail)
		}
		return cut(strings.Join(failed, "; "), MaxDetailBytes)
	}
	for _, item := range res.Resources {
		if item.Detail != "" && (item.State == ResourceFailed || item.State == ResourceUnknown || item.State == ResourceRestored) {
			return item.Detail
		}
	}
	return ""
}

// applyRun is one Apply: what it has learned and what it has done.
type applyRun struct {
	h       *Host
	req     ApplyRequest
	stack   string
	pending *coordination.PendingRequest
	out     *emitter

	ev    *evaluated
	asker *core.Asker // of the canStop jobs, once one is to be asked
	// down are the containers that what ask looked at last takes down.
	down     []string
	engine   orchestrator.Engine // as Deploy opened it, not recorded
	engineID string
	removal  *removing // a stop or down
	starting *starting // a start or restart
	jobbing  *jobbing  // a job
	unhold   func()

	// What the second plan found, and what step 6 read last.
	found observed
	final *core.Plan
	live  []liveState
	// failed are the checks the request was declined for.
	failed []Check
	// kept are the tags made of the images this request replaces.
	kept []keptTag
	// steps are the saves of the plan the gate compared.
	steps []SnapshotStep
	// removals are what the reviewed plan listed to be removed.
	removals []SnapshotRemoval
	// notes are added to the result's detail of a service's container.
	notes map[string]string
	// loginChecks has, by registry, a func() error that asks it once.
	loginChecks sync.Map

	mu            sync.Mutex
	did           steps
	heard         map[string]bool // container IDs whose output was read
	wrote         []FailedOutput
	started       bool // the journal says running: the first change may be made
	stop          context.CancelFunc
	saveErr       error
	items         []*item
	byKey         map[string]*item
	byService     map[string]*item
	known         map[string]string // container ID to name: what step 6 read and what Apply created
	jobIDs        map[string]string // job container ID to job name
	checkIDs      map[string]bool   // of jobIDs, those that run as checks
	stoppedIDs    map[string]bool   // of jobIDs, those that were stopped
	pulled        map[string]error  // before the items exist
	resolved      map[string]string // image reference to the ID it had after the pulls
	failure       error             // the first failure of an engine call
	jobFailed     bool
	hooking       bool      // a job of beforeStop or afterStart runs
	checkLate     bool      // a check was stopped because the time ran out
	readUntil     time.Time // reads are repeated until then
	timeout       time.Duration
	unknown       bool // a step ended in a way the engine did not answer
	unknownReason Reason
	reason        Reason // overrides the reason of a failed outcome
	created       map[string]bool
	// takenItems are the items of the containers that are taken over, by ID;
	// recorded says the host's record of them is written, and where is what
	// each was once the deployment ended.
	takenItems map[string]*item
	recorded   bool
	where      map[string]string
}

// with runs f holding the lock. It is the only way to hold it, so that a panic
// can never leave it held.
func (a *applyRun) with(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f()
}

func (a *applyRun) text(err error) string {
	if a.ev == nil {
		return detail(err.Error(), nil)
	}
	return detail(err.Error(), a.ev.values)
}

// runUp is steps 2 to 14 of an up.
func (a *applyRun) runUp(ctx context.Context) (Result, error) {
	h, r := a.h, a.req.Request
	ev, err := h.evaluate(ctx, r)
	if err != nil {
		return a.finish(ctx, err)
	}
	a.ev = ev
	if applyHook != nil {
		applyHook("evaluated")
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return a.finish(ctx, err)
	}
	a.timeout = ev.timeout()
	var engineID, daemonID string
	err = a.bounded(ctx, func(ctx context.Context) (err error) {
		if engineID, daemonID, err = h.identifyDaemon(ctx, engine); err != nil {
			return err
		}
		// Before the stack's lock: a marker someone removed comes back, so a dill
		// command started from now on waits for this request.
		return h.markOn(ctx, engine)
	})
	engine.Close()
	if err != nil {
		return a.finish(ctx, err)
	}
	if err := a.pending.SetEngine(engineID); err != nil {
		return a.finish(ctx, journalError(err))
	}
	// Step 3: the locks, none of them waited for. The secrets lock is last.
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

	// Step 4 on: the second plan, under the locks.
	if err := h.secretFiles(ctx, ev); err != nil {
		return a.finish(ctx, err)
	}
	// What would be shipped is read again under the locks, and is part of what
	// the gate compares with the review.
	if err := h.checkKept(a.stack); err != nil {
		return a.finish(ctx, err)
	}
	if err := h.findHeld(ctx, ev); err != nil {
		return a.finish(ctx, err)
	}
	if ev.ship, err = h.shipping(ev); err != nil {
		return a.finish(ctx, err)
	}
	if err := ev.checkRollback(); err != nil {
		return a.finish(ctx, err)
	}
	ctx, a.stop = context.WithCancel(ctx)
	defer a.stop()
	timeout := a.timeout
	var recorder core.SnapshotRecorder
	var restoreNotes core.RestoreRecorder
	if len(ev.cfg.SnapshotServices()) > 0 {
		records := &snapshotRecords{a: a}
		recorder, restoreNotes = records, records
	}
	err = core.Deploy(h.stoppingRuns(ctx, engineID, a.stack), ev.cfg, core.DeployOptions{
		Stack:           a.stack,
		Timeout:         timeout,
		Open:            h.opener(ev, &a.engine, &a.engineID),
		Wrap:            a.wrap,
		AllowPrivileged: r.AllowPrivileged,
		RecoverPanics:   true,
		StopAnyway:      a.req.StopAnyway,
		Hidden:          a.hiding(),
		Selection:       asked(r),
		Replacement:     ev.replacement(),
		SavedData: core.SavedData{Snapshots: recorder, SkipSnapshots: r.SkipSnapshots, RequestID: a.req.RequestID,
			Restore: restores(r), Restores: restoreNotes},
		Observer: core.Observer{Progress: a.progress, Gate: a.gate, Planned: func(p *core.Plan) { a.final = p },
			BeforeChange: a.beforeChange, Undo: a.restoreFiles, Checked: a.checked, Hook: a.beginHook, Step: func(point string) {
				if applyHook != nil {
					applyHook(point)
				}
			}},
	})
	if errors.Is(err, orchestrator.ErrStillWriting) {
		// Something may still be writing data: the stack is blocked until it
		// has been looked at.
		a.with(func() { a.unsure(nil, ReasonSnapshotFailed, err) })
	}
	var storage *orchestrator.StorageError
	if errors.As(err, &storage) && !a.started {
		refusal := ev.storageFailure(storage)
		a.failed, err = refusal.Checks, refusal
	}
	err = a.settleFiles(ctx, err)
	a.settleTakeOver(ctx, err)
	a.tidyKept(ctx, err)
	return a.finish(ctx, err)
}

// holdQualified takes the qualified journal's lock on Docker, where the old
// records may block the stack. release gives it back.
func (a *applyRun) holdQualified(ctx context.Context, daemonID string) error {
	if a.h.kind != Docker {
		return nil
	}
	release, err := a.h.state.HoldQualified(ctx, daemonID, a.stack, nil)
	if err != nil {
		if _, ok := errors.AsType[*coordination.InspectionRequired](err); ok {
			return &Error{Reason: ReasonStackBlocked}
		}
		return journalError(err)
	}
	a.unhold = release
	return nil
}

func (a *applyRun) release() {
	if a.unhold != nil {
		a.unhold()
	}
}

// gate is step 4: the plan under the locks must be the one reviewed. It is
// compared before anything is pulled, so a review that changed costs nothing.
func (a *applyRun) gate(ctx context.Context, p *core.Plan) error {
	var found observed
	var reviewed Plan
	err := a.bounded(ctx, func(ctx context.Context) (err error) {
		if found, err = observe(ctx, a.engine, a.ev, p); err != nil {
			return err
		}
		if err = a.h.observeSnapshots(ctx, a.engine, a.engineID, a.ev, p, &found); err != nil {
			return err
		}
		reviewed, err = a.h.review(a.ev, a.engineID, p, found)
		return err
	})
	if err != nil {
		return err
	}
	a.steps, a.removals = reviewed.Snapshots, reviewed.Removals
	if reviewed.Digest != a.req.Digest {
		return &Error{Reason: ReasonReviewChanged}
	}
	// Before the pulls, so that a refusal changes nothing at all.
	if failed := a.refused(reviewed.Checks, reviewed.DataUnknown); failed != nil {
		return failed
	}
	// Likewise a run that may not be stopped. What is carried out can differ, and
	// is looked at again before the first change.
	if _, err := a.holdRuns(ctx, reviewed, a.ev.bindRoot); err != nil {
		return err
	}
	// And a service that says no: nothing is pulled for it either.
	if err := a.ask(ctx, reviewed, a.ev.bindRoot); err != nil {
		return err
	}
	// Before anything is changed, and after every reason not to go on.
	clear := clearing{saving: map[string]bool{}, restoring: map[string]bool{}, accepting: accepting(a.req.Request)}
	for _, step := range a.steps {
		switch step.Action {
		case SnapshotSave:
			clear.saving[step.Service] = true
		case SnapshotRestore:
			clear.restoring[step.Service] = true
		}
	}
	if err := a.settleSaves(ctx, a.steps); err != nil {
		return err
	}
	if err := a.clearLeftovers(ctx, a.engine, slices.Sorted(maps.Keys(found.left)), clear); err != nil {
		return err
	}
	a.found = found
	if applyHook != nil {
		applyHook("gated")
	}
	return nil
}

// refused is the refusal of a reviewed request whose checks fail, or nil.
// unknown are the services whose data is unknown.
func (a *applyRun) refused(checks []Check, unknown []DataUnknown) error {
	failed := checkFailure(checks)
	if failed == nil {
		return nil
	}
	for _, c := range failed.Checks {
		if c.ID == CheckSnapshot && slices.ContainsFunc(unknown, func(d DataUnknown) bool { return d.Service == c.Resource.Service }) {
			failed.Reason, failed.DataUnknown = ReasonDataUnknown, unknown
		}
	}
	a.failed = failed.Checks
	return failed
}

// settleSaves runs before anything is changed: a save or restore that an
// earlier removal holds back declines the request.
func (a *applyRun) settleSaves(ctx context.Context, steps []SnapshotStep) error {
	for _, step := range steps {
		if step.Action != SnapshotSave && step.Action != SnapshotRestore {
			continue
		}
		if err := a.bounded(ctx, func(ctx context.Context) error {
			return core.SettleRemoval(ctx, a.engine, &snapshotRecords{a: a}, a.stack, step.Service)
		}); err != nil {
			return &Error{Reason: ReasonSnapshotFailed, Detail: a.text(fmt.Errorf("service %q: an earlier removal of its stored snapshots is not settled: %w", step.Service, err))}
		}
	}
	return nil
}

// beforeChange is steps 6 and 7, after every pull and check: the containers
// must be as they were reviewed, and then the journal says running.
func (a *applyRun) beforeChange(ctx context.Context) error {
	if a.final == nil || len(a.final.Changes) != len(a.found.live) {
		return &Error{Reason: ReasonReviewChanged}
	}
	var live []liveState
	var resolved map[string]string
	err := a.bounded(ctx, func(ctx context.Context) (err error) {
		if live, err = containers(ctx, a.ev.planning(a.engine), a.ev.cfg, a.stack, a.final); err != nil {
			return err
		}
		if !sameLive(live, a.found.live) {
			return &Error{Reason: ReasonReviewChanged}
		}
		resolved, err = a.resolveImages(ctx)
		return err
	})
	if err != nil {
		return err
	}
	// After the pulls, which can change what is replaced.
	found := a.found
	found.live, found.ship = live, a.ev.ship.changes()
	carried := Plan{Action: Up, Changes: changes(a.ev.cfg, a.stack, a.final, found), Hooks: hooksOf(a.final), Snapshots: a.steps}
	runs, err := a.holdRuns(ctx, carried, a.ev.bindRoot)
	if err != nil {
		return err
	}
	// Again, unless they have just said yes: the pulls can take long.
	if err := a.ask(ctx, carried, a.ev.bindRoot); err != nil {
		return err
	}
	a.live = live
	a.with(func() {
		a.resolved = resolved
		a.build()
	})
	if err := a.pending.Start(); err != nil {
		return journalError(err)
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
		return err
	}
	// All of them before anything is saved, replaced or stopped.
	if err := a.beforeStop(ctx); err != nil {
		return err
	}
	// Before any container is changed: what is about to be replaced is named,
	// so that nothing removes it.
	if err := a.keepReplaced(ctx); err != nil {
		return err
	}
	// Then the files the containers bind, before any container. With rollback,
	// what they replace is kept first.
	if ship := a.ev.ship; ship != nil && a.ev.rollback() {
		ship.keepFor, ship.containers = a.req.RequestID, map[string]string{}
		for service := range ship.restart {
			ship.containers[service] = a.ev.cfg.Services[service].EffectiveContainerName(a.stack, service)
		}
	}
	if err := a.shipBinds(ctx); err != nil {
		return err
	}
	if applyHook != nil {
		applyHook("shipped")
	}
	return a.beginTakeOver(ctx)
}

// bounded runs reads that nothing retries, as those made before the first
// change are, and gives up when the request's timeout has passed. An engine
// that accepts a connection and never answers would otherwise keep the locks
// until the caller cancels.
func (a *applyRun) bounded(ctx context.Context, f func(context.Context) error) error {
	c, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	err := f(c)
	if err != nil && ctx.Err() == nil && c.Err() != nil {
		return &Error{Reason: ReasonEngineUnavailable, Detail: "the engine did not answer in time"}
	}
	return err
}

// sameLive compares what the engine had with what was reviewed, apart from
// state that moves by itself. A tag that moved is not a difference: the
// containers carry their own image IDs.
func sameLive(now, reviewed []liveState) bool {
	if len(now) != len(reviewed) {
		return false
	}
	for i := range now {
		if stopped(now[i]) != stopped(reviewed[i]) || !slices.Equal(marshal(now[i]), marshal(reviewed[i])) {
			return false
		}
	}
	return true
}

// resolveImages reads the ID each image of a service that is created has now,
// after the pulls. Before the old container is stopped it must still have it.
func (a *applyRun) resolveImages(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	for _, change := range a.final.Changes {
		if change.Kind != plan.KindCreate && change.Kind != plan.KindRecreate {
			continue
		}
		service := a.ev.cfg.Services[change.Service]
		k := imageKey(service.ImageRef(), service.Platform)
		if _, done := out[k]; done {
			continue
		}
		id, err := a.engine.LocalImageID(ctx, service.ImageRef(), service.Platform)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, &Error{Reason: ReasonImageUnavailable, Detail: "image " + service.Image + " is not here"}
		}
		out[k] = id
	}
	return out, nil
}
