package host

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// maxRemovals is the most stored snapshots one request removes.
const maxRemovals = 10

// SnapshotRemoval is what an Up with [Request.RemoveSnapshots] would remove of
// one service whose snapshot block has a remove command.
type SnapshotRemoval struct {
	Service string
	// Snapshots are those this request removes, oldest first. A save this
	// request turns out not to make can leave one of them in place; no other is
	// ever removed. It is empty without RemoveSnapshots.
	Snapshots []RemovableSnapshot `json:",omitempty"`
	// Waiting are the others that could be removed now: all of them without
	// RemoveSnapshots, and otherwise those past the limit of a request.
	Waiting int `json:",omitempty"`
	// Why says why nothing of the service is removed, when that is not for
	// there being nothing expired.
	Why string `json:",omitempty"`
}

// RemovableSnapshot is one snapshot a request removes.
type RemovableSnapshot struct {
	ID      string
	Kind    SnapshotKind
	Created time.Time
	ImageID string
	// Retry is one whose removal was started before and did not succeed.
	Retry bool `json:",omitempty"`
}

// Why a service's snapshots are left alone.
const (
	whyRestoring = "this request restores it or accepts its data"
	whyMarked    = "a restore has marked its data, so nothing of it is removed"
	whySaving    = "an earlier snapshot command may still be running"
	whyRemoving  = "an earlier removal may still be running; stop its container, or acknowledge its request"
	whyNotAsked  = "the request does not deploy it"
)

// removeRefusal is the one rule of what may be removed, for the plan and again
// before each command. It is "" for a snapshot that may be. how is the host
// command the block names now, held are those that do not expire, and listed,
// when not nil, those the reviewed plan showed.
//
// A removal that was started and not seen to end is settled, to remove_failed,
// before it is asked about.
func removeRefusal(records []SnapshotRecord, id, how string, held, listed []string) string {
	i := slices.IndexFunc(records, func(r SnapshotRecord) bool { return r.ID == id })
	if i < 0 {
		return "there is no record of it"
	}
	record := records[i]
	switch {
	case record.State != SnapshotExpired && record.State != SnapshotRemoveFailed:
		return "it is " + string(record.State) + ", not expired"
	case record.Host != how:
		return "it was saved another way than the snapshot block says now"
	case slices.Contains(held, record.ID):
		return "a restore may need it"
	case listed != nil && !slices.Contains(listed, record.ID):
		return "the reviewed plan did not list it"
	}
	// Records are appended in order, so a newer one is a later one.
	kind := cmp.Or(record.Kind, SnapshotUpdate)
	if !slices.ContainsFunc(records[i+1:], func(r SnapshotRecord) bool {
		return r.Service == record.Service && r.State == SnapshotSaved && r.Host == how && cmp.Or(r.Kind, SnapshotUpdate) == kind
	}) {
		return "no newer snapshot of its kind is saved"
	}
	return ""
}

// removalSeen is what was found of a service before its removals are planned.
type removalSeen struct {
	why string
	// ended says that nothing of an earlier removal runs, or that it will be
	// told to stop: a record still "removing" is one to try again.
	ended bool
}

// removalServices are the services whose block has a remove command.
func removalServices(cfg *config.DillConfig) []string {
	return slices.DeleteFunc(cfg.SnapshotServices(), func(name string) bool { return len(cfg.Services[name].Snapshot.Remove) == 0 })
}

// planRemovals is what the request would remove, of the services with a remove
// command. It counts the snapshots that the saves of the plan would expire.
func planRemovals(cfg *config.DillConfig, request Request, steps []SnapshotStep, found observed, now time.Time) []SnapshotRemoval {
	services := removalServices(cfg)
	if len(services) == 0 {
		return nil
	}
	deployed := deployedServices(cfg, request)
	keep := held(request, found.notes)
	var out []SnapshotRemoval
	type candidate struct {
		service  int
		snapshot RemovableSnapshot
	}
	var all []candidate
	for _, name := range services {
		entry := SnapshotRemoval{Service: name}
		seen := found.removals[name]
		_, restoring := request.Restore[name]
		switch {
		case !deployed[name]:
			entry.Why = whyNotAsked
		case restoring || slices.Contains(request.AcceptData, name):
			entry.Why = whyRestoring
		default:
			entry.Why = seen.why
		}
		if entry.Why == "" {
			records := slices.Clone(found.history)
			for _, step := range steps {
				if step.Service == name && step.Action == SnapshotSave {
					records = append(records, SnapshotRecord{Service: name, State: SnapshotSaved, Kind: step.Kind, Host: step.Host, Created: now})
				}
			}
			expired(records, name, cfg.Services[name].Snapshot.Keep, now, keep...)
			for i := range records {
				if records[i].Service == name && records[i].State == SnapshotRemoving && seen.ended {
					records[i].State = SnapshotRemoveFailed
				}
			}
			for _, record := range records {
				if record.Service != name || removeRefusal(records, record.ID, cfg.Services[name].Snapshot.Host, keep, nil) != "" {
					continue
				}
				all = append(all, candidate{len(out), RemovableSnapshot{ID: record.ID, Kind: cmp.Or(record.Kind, SnapshotUpdate),
					Created: record.Created, ImageID: record.ImageID, Retry: record.State == SnapshotRemoveFailed}})
			}
		}
		out = append(out, entry)
	}
	// Those never tried come first, so that one that keeps failing does not
	// hold the others back.
	slices.SortStableFunc(all, func(a, b candidate) int {
		if a.snapshot.Retry != b.snapshot.Retry {
			if a.snapshot.Retry {
				return 1
			}
			return -1
		}
		return a.snapshot.Created.Compare(b.snapshot.Created)
	})
	for i, c := range all {
		if request.RemoveSnapshots && i < maxRemovals {
			out[c.service].Snapshots = append(out[c.service].Snapshots, c.snapshot)
		} else {
			out[c.service].Waiting++
		}
	}
	return out
}

// removalDigest is the part of the removals that the review's digest holds:
// what would be removed, and nothing that only changes as time passes.
func removalDigest(removals []SnapshotRemoval) map[string][]string {
	var out map[string][]string
	for _, r := range removals {
		for _, s := range r.Snapshots {
			if out == nil {
				out = map[string][]string{}
			}
			out[r.Service] = append(out[r.Service], s.ID)
		}
	}
	return out
}

// observeRemovals reads what the removals of a plan need. It changes nothing.
func (h *Host) observeRemovals(ctx context.Context, engine orchestrator.Engine, stack string, cfg *config.DillConfig, file snapshotFile, out *observed) error {
	services := removalServices(cfg)
	if len(services) == 0 {
		return nil
	}
	left, err := orchestrator.SnapshotLeftovers(ctx, engine, stack, services)
	if err != nil {
		return err
	}
	out.history, out.notes, out.removals = file.Records, file.Restores, map[string]removalSeen{}
	for _, name := range services {
		seen, l := removalSeen{ended: true}, left[name]
		switch {
		case file.Restores[name] != nil || l.Marker[orchestrator.SnapshotOperationLabel] == string(SnapshotOperationRestore):
			seen.why = whyMarked
		case l.Marker != nil || l.Container != nil:
			seen.why = whySaving
		case l.Removing != nil:
			if seen.ended = h.acknowledged(ctx, l.Removing.Labels[orchestrator.SnapshotRequestLabel]); !seen.ended {
				seen.why = whyRemoving
			}
		}
		out.removals[name] = seen
	}
	return nil
}

func (h *Host) acknowledged(ctx context.Context, requestID string) bool {
	record, err := h.state.Lookup(ctx, requestID)
	return err == nil && record.Acknowledged
}

// RemovalStopped is told by core, before a save or restore, that nothing of an
// earlier removal runs. One that was not seen to end may have removed part.
func (r *snapshotRecords) RemovalStopped(service string) error {
	stale := func(s SnapshotRecord) bool {
		return s.Service == service && s.State == SnapshotRemoving && s.RemoveRequestID != r.a.req.RequestID
	}
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	if err != nil || !slices.ContainsFunc(file.Records, stale) {
		return err
	}
	return r.change(func(f *snapshotFile) {
		for i := range f.Records {
			if stale(f.Records[i]) {
				f.Records[i].State = SnapshotRemoveFailed
			}
		}
	})
}

// setRemoval records what a snapshot's removal has come to.
func (r *snapshotRecords) setRemoval(id string, state SnapshotState) error {
	return r.change(func(f *snapshotFile) {
		for i := range f.Records {
			if f.Records[i].ID == id {
				f.Records[i].State, f.Records[i].RemoveRequestID = state, r.a.req.RequestID
			}
		}
	})
}

// Why a listed snapshot is left as it was.
const (
	afterFailure = "not removed after an earlier removal of this service did not succeed"
	afterTime    = "not removed: the request was cancelled or its time was up"
)

// removeSnapshots removes what the reviewed plan listed, after a deployment
// that succeeded and after the records say what has expired. Nothing here fails
// the request: each snapshot has its own result. It holds the stack's lock, and
// takes no longer than the request's Timeout and the time to stop a command.
func (a *applyRun) removeSnapshots(ctx context.Context, engine orchestrator.Engine) {
	if !a.req.Request.RemoveSnapshots {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	for _, removal := range a.removals {
		if len(removal.Snapshots) == 0 {
			continue
		}
		listed := make([]string, len(removal.Snapshots))
		for i, s := range removal.Snapshots {
			listed[i] = s.ID
		}
		stopped := "" // why no further removal of this service is run
		if err := a.settleRemovals(ctx, engine, removal.Service); err != nil {
			stopped = a.text(err)
		}
		for _, id := range listed {
			var it *item
			a.with(func() {
				if it = a.byKey[key(Snapshot, id)]; it == nil {
					it = a.addItem(Resource{Kind: Snapshot, Name: id, Service: removal.Service}, VerbRemove)
				}
				it.res.Verb, it.res.State, it.res.Detail, it.begun = VerbRemove, ResourceNotAttempted, "", false
			})
			if stopped == "" && ctx.Err() != nil {
				stopped = afterTime
			}
			if stopped != "" {
				a.with(func() { a.settled(it, ResourceKept, stopped) })
				continue
			}
			if why := a.removeOne(ctx, engine, removal.Service, id, listed, it); why != "" {
				stopped = why
			}
		}
	}
}

// settleRemovals gets past what an earlier removal left of a service, when
// that is allowed: a running container is told to stop only after its request
// was acknowledged.
func (a *applyRun) settleRemovals(ctx context.Context, engine orchestrator.Engine, service string) error {
	left, err := orchestrator.SnapshotLeftovers(ctx, engine, a.stack, []string{service})
	if err != nil {
		return err
	}
	l := left[service]
	switch {
	case l.Marker != nil || l.Container != nil:
		return errors.New(whySaving)
	case l.Removing != nil:
		if !a.h.acknowledged(ctx, l.Removing.Labels[orchestrator.SnapshotRequestLabel]) {
			return errors.New(whyRemoving)
		}
		if err := a.stopLeftover(ctx, engine, &leftover{service: service, container: l.Removing.ID}); err != nil {
			return errors.New(whyRemoving)
		}
	}
	return (&snapshotRecords{a: a}).RemovalStopped(service)
}

// removeOne removes one listed snapshot, if it still may be. The result says
// why no further one of the service is to be, or is "".
func (a *applyRun) removeOne(ctx context.Context, engine orchestrator.Engine, service, id string, listed []string, it *item) string {
	records := &snapshotRecords{a: a}
	file, err := a.h.readSnapshots(a.engineID, a.stack)
	if err != nil {
		a.with(func() { a.settled(it, ResourceKept, a.text(err)) })
		return afterFailure
	}
	// The mark of a restore is the engine's too: the note can be lost.
	marker, err := orchestrator.SnapshotMarker(ctx, engine, a.stack, service)
	why := ""
	switch {
	case err != nil:
		why = a.text(err)
	case marker != nil || file.Restores[service] != nil:
		why = whyMarked
	}
	block := a.ev.cfg.Services[service].Snapshot
	if why == "" {
		why = removeRefusal(file.Records, id, block.Host, held(a.req.Request, file.Restores), listed)
	}
	if why != "" {
		a.with(func() { a.settled(it, ResourceKept, "not removed: "+why) })
		return ""
	}
	was := file.Records[slices.IndexFunc(file.Records, func(r SnapshotRecord) bool { return r.ID == id })].State

	var started error
	a.with(func() { started = a.start(it) })
	if started != nil {
		return afterFailure
	}
	sum := sha256.Sum256([]byte(a.req.RequestID + "\x00" + service + "\x00remove\x00" + id))
	recorded := false
	result := core.RemoveSnapshot(ctx, engine, a.ev.cfg, core.Removal{Stack: a.stack, Service: service, SnapshotID: id,
		RunID: hex.EncodeToString(sum[:16]), RequestID: a.req.RequestID, Starting: func() error {
			if err := records.setRemoval(id, SnapshotRemoving); err != nil {
				return err
			}
			recorded = true
			if applyHook != nil {
				applyHook("snapshot-removing")
			}
			return nil
		}})
	if applyHook != nil {
		applyHook("snapshot-removed")
	}
	switch {
	case result.State == core.RemovalDone:
		err = records.setRemoval(id, SnapshotRemoved)
	case result.State == core.RemovalFailed:
		err = records.setRemoval(id, SnapshotRemoveFailed)
	case result.State == core.RemovalNotStarted && recorded:
		// Back to what it was: a retry still has part of its copy gone.
		err = records.setRemoval(id, was)
	default:
		// Unknown: the record stays "removing".
		err = nil
	}
	text := detail(result.Detail, a.ev.values)
	a.with(func() {
		it.res.Stopped = result.State != core.RemovalUnknown
		switch {
		case err != nil:
			a.fail(it, ReasonStateUnavailable, fmt.Errorf("cannot record the removal: %w", err))
		case result.State == core.RemovalDone:
			a.done(it)
		case result.State == core.RemovalNotStarted:
			a.settled(it, ResourceKept, "not removed: "+text)
		default:
			a.fail(it, ReasonSnapshotFailed, errors.New(text))
			if result.State == core.RemovalUnknown {
				it.res.State = ResourceUnknown
				a.save()
			}
		}
	})
	if result.State == core.RemovalDone && err == nil {
		return ""
	}
	return afterFailure
}
