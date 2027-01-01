package server

import (
	"context"
	"errors"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

const (
	// keepWaiting, keepTrouble and keepRunning are how often the storage of an
	// app is looked at while it waits, while it runs without its storage or its
	// health, and while it runs well. Each look makes and removes a container
	// for each storage, and one target has one look at a time.
	keepWaiting = 30 * time.Second
	keepTrouble = 5 * time.Minute
	keepRunning = 15 * time.Minute
	// keepRequests bounds the starts and restarts that run at once.
	keepRequests = 4
	// keepStarts is how often a start is tried that does not help.
	keepStarts = 5
	// keepCalm is how long an app is healthy before its restarts are forgotten.
	keepCalm = time.Hour
	// keepTurn is how long an app is given to be healthy before those after it
	// in a group are started all the same.
	keepTurn = 2 * time.Minute
	// keepJobPause is how long an app is left after a job was in the way, as
	// each try plans on its host.
	keepJobPause = time.Minute
)

// startPauses and restartPauses are the time after the first, second and later
// tries that did not help.
var (
	startPauses   = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}
	restartPauses = []time.Duration{15 * time.Minute, time.Hour}
)

func pauseAfter(pauses []time.Duration, tries int) time.Duration {
	return pauses[min(tries, len(pauses))-1]
}

// keptSample is what one read of a target's containers says of one stack.
type keptSample struct {
	stack  *store.Stack
	res    webhooks.Resource
	target webhooks.Resource
	// down and up are the services whose container does not start without its
	// storage, by whether it runs.
	down, up  []string
	unhealthy []string
	// lost and stale are the services that have lost the network they share
	// with one that runs: down because it did not when they were started, or
	// running since before it was started again.
	lost, stale []string
	// owners says whose network a service shares, for each that shares one.
	owners map[string]string
	// ready says that every container of the app runs and none is unhealthy or
	// still starting up.
	ready bool
	// unknown says that something of the stack could not be judged.
	unknown bool
	// held says whether a request on the stack is open or a move holds it.
	held func() bool
}

// startable is services without those a person stopped, and without those that
// share the network of one, which could not start or restart without it.
func (s keptSample) startable(stops deploys.Stops, services []string) []string {
	return slices.DeleteFunc(slices.Clone(services), func(service string) bool {
		owner, shares := s.owners[service]
		return stops.StoppedService(service) || shares && stops.StoppedService(owner)
	})
}

// keeperWork is what a keeper asks and does.
type keeperWork interface {
	Settings(ctx context.Context, stackID string) (webhooks.Reliability, error)
	Kept(ctx context.Context, stackID, targetID string) (webhooks.KeptApp, error)
	Keep(ctx context.Context, stack, target webhooks.Resource, k webhooks.KeptApp, told, reason string, services []string) error
	// Storage looks at the storage of a stack's containers, on its host.
	Storage(ctx context.Context, st *store.Stack) (*agentapi.CheckStorageResponse, error)
	// May says why nothing may be started now, or nil. deployed is when the
	// stack was last deployed.
	May(ctx context.Context, st *store.Stack) (deployed time.Time, err error)
	// Stops is what a person stopped of the stack, which May allows of a stack
	// that is stopped only in part.
	Stops(st *store.Stack) deploys.Stops
	// Before is the identities of the stacks that come before this one: the
	// foundations, then those its groups put before it.
	Before(stackID string) ([]string, error)
	// Request sends an ordinary start or restart and waits for it. alone
	// leaves what the services depend on as it is.
	Request(ctx context.Context, st *store.Stack, action hostdeploy.Action, services []string, alone bool) error
}

// keptApp is what a keeper has seen of one stack on one target.
type keptApp struct {
	keptSample
	busy bool // a look or a request of it runs

	look  time.Time // when its storage is looked at next
	fails int       // looks in a row that did not answer
	waits []string  // the services the engine held back
	since time.Time // since when they are known to wait
	gone  bool      // its storage was gone at the last look

	turn    time.Time // since when only its turn in a group holds it back
	started time.Time // when Brine last sent a start of it, until it is ready

	cut   []string // the services that were lost or stale at the last sample
	yield bool     // the last sample was spent on them, so this one is not

	ill  map[string]time.Time // unhealthy services, and since when
	well time.Time            // since when nothing is
}

// keeper starts apps whose storage was late after a reboot, once it is there,
// brings back what lost the network it shares, and restarts apps that stay
// unhealthy. It goes by the samples behind the alerts of broken apps and reads
// no container itself.
type keeper struct {
	work keeperWork
	now  func() time.Time

	mu       sync.Mutex
	apps     map[string]*keptApp // by target and stack ID
	looking  map[string]bool     // by target ID
	requests int
	blocked  map[string]time.Time // by target and stack ID, while a job is in the way
	workers  sync.WaitGroup
	ctx      context.Context // ends when Brine stops
	stopped  bool
}

func newKeeper(ctx context.Context, work keeperWork) *keeper {
	return &keeper{work: work, now: time.Now, ctx: ctx, apps: map[string]*keptApp{}, looking: map[string]bool{}, blocked: map[string]time.Time{}}
}

// wait returns when ctx has ended and with it all that was started.
func (k *keeper) wait() {
	<-k.ctx.Done()
	k.mu.Lock()
	k.stopped = true // so that a sample adds none while they are waited for
	k.mu.Unlock()
	k.workers.Wait()
}

func keptKey(targetID, stackID string) string { return targetID + "|" + stackID }

// forget drops what is known of a target that cannot be read: nothing is known
// to have lasted.
func (k *keeper) forget(targetID string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for key, a := range k.apps {
		if a.target.ID == targetID && !a.busy {
			delete(k.apps, key)
		}
	}
}

// waiting is the services of a stack that wait for storage, and since when.
func (k *keeper) waiting(targetID, stackID string) ([]string, time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if a := k.apps[keptKey(targetID, stackID)]; a != nil {
		return slices.Clone(a.waits), a.since
	}
	return nil, time.Time{}
}

// sample takes one read of every stack of a target, and starts what is due.
func (k *keeper) sample(targetID string, samples []keptSample) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return
	}
	now := k.now()
	seen := map[string]bool{}
	for _, s := range samples {
		key := keptKey(targetID, s.res.ID)
		seen[key] = true
		a := k.apps[key]
		if a == nil {
			a = &keptApp{ill: map[string]time.Time{}}
			k.apps[key] = a
		}
		if !slices.Equal(a.down, s.down) {
			a.look = time.Time{}
		}
		a.keptSample = s
		// Seen twice before anything is done: what restarts or replaces the
		// one whose network they share may still be at them.
		cut := slices.Concat(s.lost, s.stale)
		again := len(cut) > 0 && slices.Equal(cut, a.cut)
		a.cut = cut
		if s.ready {
			a.started = time.Time{}
		}
		a.waits = slices.DeleteFunc(a.waits, func(service string) bool { return !slices.Contains(s.down, service) })
		if len(a.waits) == 0 {
			a.since = time.Time{}
		}
		if a.busy {
			continue
		}
		if len(s.down)+len(s.up)+len(s.unhealthy)+len(a.ill)+len(cut) > 0 && s.held() {
			// A deploy, a person or a move is at it: every time starts again.
			a.ill, a.well, a.cut = map[string]time.Time{}, time.Time{}, nil
			continue
		}
		wasIll := len(a.ill) > 0
		a.health(now)
		if !wasIll && len(a.ill) > 0 {
			a.look = time.Time{} // it is not restarted if its storage is gone
		}
		// What stays cut off, as with the switch off, does not hold up the rest.
		yield := a.yield
		a.yield = false
		switch {
		case again && !yield:
			a.yield = true
			k.start(a, func() { k.reconnect(a) })
		case len(s.down)+len(s.up) > 0 && !now.Before(a.look) && !k.looking[targetID]:
			k.looking[targetID] = true
			k.start(a, func() { k.storage(a, func() { k.mu.Lock(); delete(k.looking, targetID); k.mu.Unlock() }) })
		case len(a.ill) > 0 || !a.well.IsZero() && now.Sub(a.well) >= keepCalm:
			k.start(a, func() { k.restart(a) })
		}
	}
	for key, a := range k.apps {
		if a.target.ID == targetID && !seen[key] && !a.busy {
			delete(k.apps, key)
		}
	}
}

// health notes since when services are unhealthy. What is not known is neither.
func (a *keptApp) health(now time.Time) {
	ill := map[string]time.Time{}
	for _, service := range a.unhealthy {
		ill[service] = now
		if since, ok := a.ill[service]; ok {
			ill[service] = since
		}
	}
	a.ill = ill
	switch {
	case len(ill) > 0 || a.unknown || len(a.cut) > 0:
		a.well = time.Time{}
	case a.well.IsZero():
		a.well = now
	}
}

// start runs do for an app that nothing else runs for. The lock is held.
func (k *keeper) start(a *keptApp, do func()) {
	a.busy = true
	k.workers.Go(func() {
		defer func() {
			k.mu.Lock()
			a.busy = false
			k.mu.Unlock()
		}()
		do()
	})
}

// request sends a start or restart, unless as many run as may.
func (k *keeper) request(s keptSample, action hostdeploy.Action, services []string, alone bool) (sent bool, err error) {
	key := keptKey(s.target.ID, s.res.ID)
	k.mu.Lock()
	if k.requests >= keepRequests || s.held() || k.now().Before(k.blocked[key]) {
		k.mu.Unlock()
		return false, nil
	}
	delete(k.blocked, key)
	k.requests++
	k.mu.Unlock()
	defer func() { k.mu.Lock(); k.requests--; k.mu.Unlock() }()
	err = k.work.Request(k.ctx, s.stack, action, services, alone)
	// A job is in the way: nothing was tried.
	if held := (*hostdeploy.JobsError)(nil); errors.As(err, &held) {
		k.mu.Lock()
		k.blocked[key] = k.now().Add(keepJobPause)
		k.mu.Unlock()
		return false, nil
	}
	return true, err
}

// storage looks at the app's storage. It starts what waited for it, and tells
// when the wait is long or storage is gone under an app that runs. looked is
// called once the look is over, before anything is started.
func (k *keeper) storage(a *keptApp, looked func()) {
	k.mu.Lock()
	s, since, wasGone := a.keptSample, a.since, a.gone
	k.mu.Unlock()
	found, err := k.work.Storage(k.ctx, s.stack)
	looked()
	now := k.now()
	// A service a person stopped is not waited for. Of a stack stopped as a
	// whole, what waits is still shown.
	down := s.down
	if stops := k.work.Stops(s.stack); !stops.Stopped() {
		down = s.startable(stops, down)
	}
	var waits []string
	reason, gone := "", false
	for _, service := range found.GetWaiting() {
		if slices.Contains(down, service) {
			waits = append(waits, service)
		}
	}
	for _, h := range found.GetStorage() {
		of := s.up
		if len(waits) > 0 {
			of = waits
		}
		if h.GetState() == agentapi.StorageState_STORAGE_STATE_PRESENT || !slices.ContainsFunc(h.GetServices(), func(service string) bool { return slices.Contains(of, service) }) {
			continue
		}
		gone = true
		if reason == "" || h.GetState() == agentapi.StorageState_STORAGE_STATE_MISSING {
			reason = map[bool]string{true: "missing", false: "unreadable"}[h.GetState() == agentapi.StorageState_STORAGE_STATE_MISSING]
		}
	}
	k.mu.Lock()
	switch {
	case err != nil:
		// Not known, so what was known of it stays and nothing is done.
		a.fails++
		a.look = now.Add(min(keepWaiting<<min(a.fails, 4), keepTrouble))
		k.mu.Unlock()
		return
	case len(waits) > 0:
		a.look = now.Add(keepWaiting)
		if since.IsZero() {
			since = now
		}
	case gone && !wasGone:
		a.look = now.Add(keepWaiting) // once more before it is told
	case gone || len(a.ill) > 0:
		a.look = now.Add(keepTrouble)
	default:
		a.look = now.Add(keepRunning)
	}
	a.fails, a.waits, a.since, a.gone = 0, waits, since, gone
	if len(waits) == 0 {
		a.since = time.Time{}
	}
	if len(waits) == 0 || gone {
		a.turn = time.Time{}
	}
	k.mu.Unlock()

	kept, err := k.work.Kept(k.ctx, s.res.ID, s.target.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	if len(waits) == 0 {
		next := kept
		next.Starts = 0
		switch {
		case gone && wasGone && kept.Storage != "gone":
			next.Storage = "gone"
			k.keep(s, next, webhooks.StorageLate, "gone", s.up)
		case !gone && kept.Storage != "":
			// Stopped instead of started, so there is nothing to be glad about:
			// nor while the storage of a stopped one is still away.
			told := webhooks.StorageBack
			away := func(h *agentapi.HeldStorage) bool { return h.GetState() != agentapi.StorageState_STORAGE_STATE_PRESENT }
			if len(down) > 0 || slices.ContainsFunc(found.GetStorage(), away) {
				told = ""
			}
			next.Storage = ""
			k.keep(s, next, told, "", s.up)
		case next != kept:
			k.keep(s, next, "", "", nil)
		}
		return
	}
	settings, err := k.work.Settings(k.ctx, s.res.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	_, may := k.work.May(k.ctx, s.stack)
	if errors.Is(may, deploys.ErrStoppedByPerson) {
		return // Docker tries restart = "always" even then
	}
	if !gone {
		switch {
		case !settings.StartHeld:
			reason = "starts_off"
		case kept.Starts >= keepStarts:
			reason = "start_failed"
		case kept.Starts > 0 && now.Sub(kept.At) < pauseAfter(startPauses, kept.Starts):
			reason = "start_failed"
		case may != nil:
			reason = "held"
		default:
			if !k.inTurn(a) {
				return // looked at again soon
			}
			// Of the first start since it was ready, so that one that keeps
			// stopping holds those after it back only once.
			k.mu.Lock()
			first := a.started.IsZero()
			if first {
				a.started = k.now()
			}
			k.mu.Unlock()
			sent, err := k.request(s, hostdeploy.ActionStart, waits, false)
			if !sent {
				if first {
					k.mu.Lock()
					a.started = time.Time{}
					k.mu.Unlock()
				}
				return
			}
			if err == nil {
				k.mu.Lock()
				a.waits, a.since, a.look = nil, time.Time{}, time.Time{}
				k.mu.Unlock()
				return
			}
			k.logf(s, err)
			reason = "start_failed"
			kept.Starts, kept.At = kept.Starts+1, k.now()
			k.keep(s, kept, "", "", nil)
		}
	}
	if now.Sub(since) >= time.Duration(settings.AlertMinutes)*time.Minute && kept.Storage != reason {
		kept.Storage = reason
		k.keep(s, kept, webhooks.StorageLate, reason, waits)
	}
}

// inTurn reports whether a may be started now: each stack before it, the
// foundations and those a group puts before it, is ready, or has had keepTurn
// since Brine started it. One that Brine has not started is waited for that
// long for each stack before a, so that those ahead of it get their turns, and
// no longer: an app is never left down by the order. An order that cannot be
// read gives none.
func (k *keeper) inTurn(a *keptApp) bool {
	k.mu.Lock()
	id := a.res.ID
	k.mu.Unlock()
	before, err := k.work.Before(id)
	if err != nil {
		log.Printf("reliability: the order of stacks is not known: %v", err)
		return true
	}
	now := k.now()
	k.mu.Lock()
	defer k.mu.Unlock()
	if a.turn.IsZero() {
		a.turn = now
	}
	for _, stackID := range before {
		var first *keptApp
		for _, other := range k.apps {
			if other.res.ID == stackID {
				first = other
			}
		}
		switch {
		case first != nil && first.ready:
		case first != nil && !first.started.IsZero():
			if now.Sub(first.started) < keepTurn {
				return false
			}
		case now.Sub(a.turn) < time.Duration(len(before))*keepTurn:
			return false
		}
	}
	return true
}

// reconnect starts what could not start before the one whose network it shares
// ran, and restarts what that one has left without a network. It is what
// starts apps when storage is back, with the same switch, tries and pauses.
func (k *keeper) reconnect(a *keptApp) {
	k.mu.Lock()
	s := a.keptSample
	k.mu.Unlock()
	settings, err := k.work.Settings(k.ctx, s.res.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	if !settings.StartHeld {
		return
	}
	kept, err := k.work.Kept(k.ctx, s.res.ID, s.target.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	deployed, err := k.work.May(k.ctx, s.stack)
	if err != nil {
		return // a person's Stop, an unknown outcome or a hold; it is asked again
	}
	if deployed.After(kept.Joined) {
		kept.Joins = 0
	}
	now := k.now()
	if kept.Joins >= keepStarts || kept.Joins > 0 && now.Sub(kept.Joined) < pauseAfter(startPauses, kept.Joins) || !k.inTurn(a) {
		return
	}
	// Counted first, as a restart is.
	before := kept
	kept.Joins, kept.Joined = kept.Joins+1, now
	if !k.keep(s, kept, "", "", nil) {
		return
	}
	k.mu.Lock()
	first := a.started.IsZero()
	if first {
		a.started = now
	}
	k.mu.Unlock()
	// A restart also starts what is down.
	action := hostdeploy.ActionStart
	if len(s.stale) > 0 {
		action = hostdeploy.ActionRestart
	}
	sent, err := k.request(s, action, slices.Concat(s.lost, s.stale), true)
	k.mu.Lock()
	a.turn = time.Time{}
	if !sent && first {
		a.started = time.Time{}
	}
	k.mu.Unlock()
	if !sent {
		k.keep(s, before, "", "", nil)
		return
	}
	if err != nil {
		k.logf(s, err)
	}
}

// restart restarts the services that are unhealthy for long enough, forgets the
// tries of an app that is well, and tells when they are used up.
func (k *keeper) restart(a *keptApp) {
	k.mu.Lock()
	s, well, gone := a.keptSample, a.well, a.gone
	ill := map[string]time.Time{}
	maps.Copy(ill, a.ill)
	k.mu.Unlock()
	now := k.now()
	settings, err := k.work.Settings(k.ctx, s.res.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	var due []string
	for service, since := range ill {
		if now.Sub(since) >= time.Duration(settings.Minutes)*time.Minute {
			due = append(due, service)
		}
	}
	if len(due) > 0 {
		due = s.startable(k.work.Stops(s.stack), due)
	}
	slices.Sort(due)
	if gone && len(ill) > 0 {
		return // a restart would leave it down
	}
	calm := !well.IsZero() && now.Sub(well) >= keepCalm
	if !calm && (len(due) == 0 || !settings.Restart) {
		return
	}
	kept, err := k.work.Kept(k.ctx, s.res.ID, s.target.ID)
	if err != nil {
		k.logf(s, err)
		return
	}
	if calm {
		if kept.Restarts > 0 || kept.Spent != "" || kept.Joins > 0 {
			kept.Restarts, kept.Spent, kept.Joins, kept.Joined = 0, "", 0, time.Time{}
			k.keep(s, kept, "", "", nil)
		}
		k.mu.Lock()
		a.well = now // asked again in an hour
		k.mu.Unlock()
		return
	}
	deployed, err := k.work.May(k.ctx, s.stack)
	if err != nil {
		return // a person's Stop, an unknown outcome or a hold; it is asked again
	}
	if deployed.After(kept.At) {
		kept.Restarts, kept.Spent = 0, ""
	}
	switch {
	case kept.Restarts >= settings.Tries:
		if kept.Spent == "" {
			kept.Spent = "spent"
			k.keep(s, kept, webhooks.RestartsSpent, "", due)
		}
		return
	case kept.Restarts > 0 && now.Sub(kept.At) < pauseAfter(restartPauses, kept.Restarts):
		return
	}
	// Counted first: a Brine that ends meanwhile does not try it once more.
	before := kept
	kept.Restarts, kept.At = kept.Restarts+1, now
	if !k.keep(s, kept, "", "", nil) {
		return
	}
	sent, err := k.request(s, hostdeploy.ActionRestart, due, false)
	if !sent {
		k.keep(s, before, "", "", nil) // with its time: nothing was tried
		return
	}
	if err != nil {
		k.logf(s, err)
	}
	k.mu.Lock()
	a.ill = map[string]time.Time{}
	k.mu.Unlock()
}

func (k *keeper) keep(s keptSample, kept webhooks.KeptApp, told, reason string, services []string) bool {
	err := k.work.Keep(k.ctx, s.res, s.target, kept, told, reason, services)
	if err != nil {
		k.logf(s, err)
	}
	return err == nil
}

func (k *keeper) logf(s keptSample, err error) {
	if k.ctx.Err() == nil {
		log.Printf("reliability: stack %s: %v", s.stack.Name, err)
	}
}
