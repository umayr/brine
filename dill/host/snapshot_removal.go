package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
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
	// Why says why nothing of the service is removed, or why some expired
	// snapshots are left alone, when that is not for the limit.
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
	whyElsewhere = "expired snapshots are left alone that were saved with other mounts or environment than the block has now, or without a note of them, as by Dill 0.31.0"
	whyNotAsked  = "the request does not deploy it"
)

// removeRefusal is the one rule of what may be removed, for the plan and again
// before each command. It is "" for a snapshot that may be. how is the host
// command the block names now, place its mounts and environment, held are those that do not expire, and listed,
// when not nil, those the reviewed plan showed.
//
// A removal that was started and not seen to end is settled, to remove_failed,
// before it is asked about.
func removeRefusal(records []SnapshotRecord, id, how, place string, held, listed []string) string {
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
	case record.Place == "":
		return "where it was saved is not recorded, as by Dill 0.31.0"
	case record.Place != place:
		return "the snapshot block's mounts or environment changed since it was saved"
	case slices.Contains(held, record.ID):
		return "a restore may need it"
	case listed != nil && !slices.Contains(listed, record.ID):
		return "the reviewed plan did not list it"
	}
	// Records are appended in order, so a newer one is a later one.
	kind := cmp.Or(record.Kind, SnapshotUpdate)
	if !slices.ContainsFunc(records[i+1:], func(r SnapshotRecord) bool {
		return r.Service == record.Service && r.State == SnapshotSaved && r.Host == how && r.Place == place && cmp.Or(r.Kind, SnapshotUpdate) == kind
	}) {
		return "no newer snapshot of its kind is saved"
	}
	return ""
}

// removalSeen is what was found of a service before its removals are planned.
type removalSeen struct {
	why   string
	place string // of the snapshot block as it is now
}

// place is the fingerprint of where a service's snapshot block saves: its
// mounts and its environment, keyed since the latter can hold secrets. A place
// named only in the command's text is not in it. A host command has only its
// name: what the host does under it cannot be seen.
func (h *Host) place(cfg *config.DillConfig, stack, service string) string {
	spec := cfg.Services[service].Snapshot
	if spec.Host != "" {
		return h.state.Sign(marshal(struct{ Host string }{spec.Host}))
	}
	mounts, err := spec.Workload().NormalizedVolumes()
	if err != nil {
		return ""
	}
	type mount struct {
		Type, Source, Target, Driver string
		Options                      map[string]string
	}
	var at []mount
	for _, m := range mounts {
		one := mount{Type: m.Type, Source: m.Source, Target: m.Target}
		if m.Type == "volume" {
			one.Source = m.EngineName(stack)
			if d := m.Declaration; d != nil {
				one.Driver, one.Options = d.Driver, d.DriverOptions
			}
		}
		at = append(at, one)
	}
	slices.SortFunc(at, func(a, b mount) int { return cmp.Compare(a.Target, b.Target) })
	data := marshal(struct {
		Mounts      []mount
		Environment map[string]string
	}{at, spec.Environment})
	if data == nil {
		return ""
	}
	return h.state.Sign(data)
}

// removalServices are the services whose block can remove a stored snapshot.
func removalServices(cfg *config.DillConfig) []string {
	return slices.DeleteFunc(cfg.SnapshotServices(), func(name string) bool { return !cfg.Services[name].Snapshot.Removes() })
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
					records = append(records, SnapshotRecord{Service: name, State: SnapshotSaved, Kind: step.Kind, Host: step.Host, Place: seen.place, Created: now})
				}
			}
			expired(records, name, cfg.Services[name].Snapshot.Keep, now, keep...)
			for i := range records {
				// Under the lock, what an earlier request left running is told
				// to stop first.
				if records[i].Service == name && records[i].State == SnapshotRemoving {
					records[i].State = SnapshotRemoveFailed
				}
			}
			how := cfg.Services[name].Snapshot.Host
			for _, record := range records {
				if record.Service == name && record.Host == how && record.Place != seen.place &&
					(record.State == SnapshotExpired || record.State == SnapshotRemoveFailed) {
					entry.Why = whyElsewhere
				}
				if record.Service != name || removeRefusal(records, record.ID, how, seen.place, keep, nil) != "" {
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
		seen, l := removalSeen{place: h.place(cfg, stack, name)}, left[name]
		switch {
		case file.Restores[name] != nil || l.Marker[orchestrator.SnapshotOperationLabel] == string(SnapshotOperationRestore):
			seen.why = whyMarked
		case l.Marker != nil || l.Container != nil:
			seen.why = whySaving
		case cfg.Services[name].Snapshot.Host != "":
			seen.why = h.refusedRemoval(ctx, stack, cfg.Services[name].Snapshot.Host)
		}
		out.removals[name] = seen
	}
	return nil
}

// refusedRemoval is why the host runs no removal under a name, or "".
func (h *Host) refusedRemoval(ctx context.Context, stack, name string) string {
	if h.snapshots == nil {
		return fmt.Sprintf("this host runs no host commands, so %q removes nothing", name)
	}
	switch allowed, err := h.snapshots.Allowed(ctx, name, stack, SnapshotOperationRemove); {
	case err != nil:
		return fmt.Sprintf("could not check whether host command %q may remove", name)
	case !allowed:
		return fmt.Sprintf("host command %q is not allowed to remove for this stack", name)
	}
	return ""
}

// RemovalSent reports that a removal's command may have been run.
func (r *snapshotRecords) RemovalSent(service, id string) (bool, error) {
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(file.Records, func(s SnapshotRecord) bool { return s.Service == service && s.ID == id })
	// Without a record, nothing says it was not.
	return i < 0 || file.Records[i].State == SnapshotRemoving, nil
}

// left reports a record of a removal that an earlier request may still run.
func (r *snapshotRecords) left(s SnapshotRecord, service string) bool {
	return s.Service == service && s.State == SnapshotRemoving && s.RemoveRequestID != r.a.req.RequestID
}

// RemovalsLeft are the runs of a host command that the records of earlier
// requests name. A record a v0.31.0 host rewrote names none.
func (r *snapshotRecords) RemovalsLeft(service string) (map[string]string, error) {
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, s := range file.Records {
		if r.left(s, service) && s.Host != "" && s.RemoveRequestID != "" {
			out[s.ID] = core.RemovalRunID(s.RemoveRequestID, service, s.ID)
		}
	}
	return out, nil
}

// RemovalStopped is told by core that nothing of an earlier removal runs. One
// that was not seen to succeed may have removed part.
func (r *snapshotRecords) RemovalStopped(service string, removed []string) error {
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	if err != nil || !slices.ContainsFunc(file.Records, func(s SnapshotRecord) bool { return r.left(s, service) }) {
		return err
	}
	return r.change(func(f *snapshotFile) {
		for i := range f.Records {
			switch {
			case !r.left(f.Records[i], service):
			case slices.Contains(removed, f.Records[i].ID):
				f.Records[i].State = SnapshotRemoved
			default:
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

// settleRemovals gets past what an earlier removal left of a service, as a save
// does: under the stack's lock its request is over, so its container is told to
// stop, and has to be removed before the snapshot is touched again.
func (a *applyRun) settleRemovals(ctx context.Context, engine orchestrator.Engine, service string) error {
	left, err := orchestrator.SnapshotLeftovers(ctx, engine, a.stack, []string{service})
	if err != nil {
		return err
	}
	if l := left[service]; l.Marker != nil || l.Container != nil {
		return errors.New(whySaving)
	}
	return core.SettleRemoval(ctx, engine, a.h.snapshots, &snapshotRecords{a: a}, a.stack, service)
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
	// Settling an earlier removal can have found that it had succeeded.
	if slices.ContainsFunc(file.Records, func(r SnapshotRecord) bool { return r.ID == id && r.State == SnapshotRemoved }) {
		var started error
		a.with(func() {
			if started = a.start(it); started == nil {
				it.res.Stopped = true
				a.done(it)
			}
		})
		if started != nil {
			return afterFailure
		}
		return ""
	}
	block := a.ev.cfg.Services[service].Snapshot
	if why == "" {
		why = removeRefusal(file.Records, id, block.Host, a.h.place(a.ev.cfg, a.stack, service), held(a.req.Request, file.Restores), listed)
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
	recorded := false
	result := core.RemoveSnapshot(ctx, engine, a.ev.cfg, core.Removal{Stack: a.stack, Service: service, SnapshotID: id,
		RunID: core.RemovalRunID(a.req.RequestID, service, id), RequestID: a.req.RequestID, Runner: a.h.snapshots, Starting: func() error {
			if applyHook != nil {
				applyHook("snapshot-marked")
			}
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
	if applyHook != nil {
		applyHook("snapshot-recorded")
	}
	if err == nil && result.Settled != nil {
		result.Settled()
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
