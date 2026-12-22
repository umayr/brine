package host

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// SnapshotState is what became of a snapshot.
type SnapshotState string

const (
	// SnapshotSaving is a save that is running now.
	SnapshotSaving SnapshotState = "saving"
	SnapshotSaved  SnapshotState = "saved"
	SnapshotFailed SnapshotState = "failed"
	// SnapshotUnknown is a save whose end is not known. It is not to be relied
	// on.
	SnapshotUnknown SnapshotState = "unknown"
	// SnapshotExpired is a saved snapshot past what its service keeps. Dill has
	// removed nothing: the data is still wherever the command put it.
	SnapshotExpired SnapshotState = "expired"
	// SnapshotRemoving is a removal that is running now.
	SnapshotRemoving SnapshotState = "removing"
	// SnapshotRemoved is a snapshot whose copy the remove command deleted.
	SnapshotRemoved SnapshotState = "removed"
	// SnapshotRemoveFailed is a removal that was started, or about to start,
	// and did not succeed.
	// Part of the copy may be gone, so it cannot be restored.
	SnapshotRemoveFailed SnapshotState = "remove_failed"
	// SnapshotRemoveUnknown is how [Host.Snapshots] lists a removal whose end
	// is not known. It cannot be restored either.
	SnapshotRemoveUnknown SnapshotState = "remove_unknown"
)

// SnapshotRecord is one save of a service's data.
type SnapshotRecord struct {
	// ID is what the command was given as DILL_SNAPSHOT_ID.
	ID      string        `json:"id"`
	Service string        `json:"service"`
	State   SnapshotState `json:"state"`
	Created time.Time     `json:"created"`
	// RequestID is the Apply that saved it.
	RequestID string `json:"requestId"`
	// ImageID is the image the data had been run with: what to give in
	// [Request.Images] to go back to it.
	ImageID string `json:"imageId"`
	// Host is the name of the host command that saved it, when one did.
	Host string `json:"host,omitempty"`
	// Kind says why it was saved.
	Kind SnapshotKind `json:"kind,omitempty"`
	// RemoveRequestID is the Apply that last started to remove it.
	RemoveRequestID string `json:"removeRequestId,omitempty"`
	// Place is a keyed fingerprint of the mounts and environment the snapshot
	// block had when it was saved. A remove command is run only for one saved
	// with those the block has now.
	Place string `json:"place,omitempty"`
}

// SnapshotKind is why a snapshot was saved.
type SnapshotKind string

const (
	// SnapshotUpdate is saved before an update changes the image.
	SnapshotUpdate SnapshotKind = "update"
	// SnapshotSafety is saved before a restore replaces the data.
	SnapshotSafety SnapshotKind = "safety"
)

// SnapshotAction is what an Up does about one service's snapshot.
type SnapshotAction string

const (
	// SnapshotSave is a save that runs, or may run: one for an image not known
	// until it is pulled can turn out not to be needed.
	SnapshotSave SnapshotAction = "save"
	// SnapshotSkip is a save left out because the request named the service in
	// SkipSnapshots.
	SnapshotSkip SnapshotAction = "skipped"
	// SnapshotNotNeeded is a service whose data was run with the image it is
	// created from, or with none that is recorded.
	SnapshotNotNeeded SnapshotAction = "not_needed"
	// SnapshotRestore is a snapshot the request puts back.
	SnapshotRestore SnapshotAction = "restore"
)

// SnapshotStep is what an Up does about a service that has a snapshot block
// and that it creates or replaces.
type SnapshotStep struct {
	Service string
	Action  SnapshotAction
	// Detail says why a [SnapshotNotNeeded] is one.
	Detail string `json:",omitempty"`
	// Host is the name of the host command of the block, when it names one.
	Host string `json:",omitempty"`
	// WhileRunning means the service is not stopped for the save. It and
	// SharedWith are of a [SnapshotSave] only.
	WhileRunning bool
	// SharedWith are the other running containers of the stack that mount what
	// this service or its snapshot mounts. Stopping the service does not stop
	// them.
	SharedWith []string `json:",omitempty"`
	// Kind is [SnapshotSafety] on the step that saves, or leaves out, the
	// current data of a restored service. It comes before the restore's step.
	Kind SnapshotKind `json:",omitempty"`
	// SnapshotID, Created and ImageID are of the snapshot a [SnapshotRestore]
	// puts back: what was written after Created is lost, and ImageID is the
	// image the service is created on.
	SnapshotID string    `json:",omitempty"`
	Created    time.Time `json:",omitzero"`
	ImageID    string    `json:",omitempty"`
	// Stops are the running containers that depend on a restored service and
	// are stopped for the restore.
	Stops []string `json:",omitempty"`
}

// maxSnapshotsGivenUp is how many failed and unknown records a service keeps.
const maxSnapshotsGivenUp = 100

type snapshotFile struct {
	Records []SnapshotRecord `json:"records"`
	// Images is the image ID each service was last run with, for one that has
	// no container to say.
	Images map[string]string `json:"images,omitempty"`
	// Restores notes the services whose data is unknown.
	Restores map[string]*restoreNote `json:"restores,omitempty"`
}

func (h *Host) readSnapshots(engineID, stack string) (snapshotFile, error) {
	var file snapshotFile
	data, err := h.state.ReadSnapshots(engineID, stack)
	if err != nil {
		return file, journalError(err)
	}
	if data != nil && json.Unmarshal(data, &file) != nil {
		return file, &Error{Reason: ReasonStateUnavailable}
	}
	return file, nil
}

// Snapshots lists what was saved for a stack on this host's engine, newest
// first. It changes nothing.
func (h *Host) Snapshots(ctx context.Context, stack string) ([]SnapshotRecord, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, planError(ctx, err, nil)
	}
	defer engine.Close()
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return nil, planError(ctx, err, nil)
	}
	file, err := h.readSnapshots(engineID, stack)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(file.Records)
	for i := range out {
		out[i].Kind = cmp.Or(out[i].Kind, SnapshotUpdate)
		// One whose request is over is not being saved or removed any more.
		over := func(requestID string) bool {
			record, err := h.state.Lookup(ctx, requestID)
			return err != nil || record.Phase != coordination.PhaseRunning
		}
		switch {
		case out[i].State == SnapshotSaving && over(out[i].RequestID):
			out[i].State = SnapshotUnknown
		case out[i].State == SnapshotRemoving && over(out[i].RemoveRequestID):
			out[i].State = SnapshotRemoveUnknown
		}
	}
	slices.SortStableFunc(out, func(a, b SnapshotRecord) int { return b.Created.Compare(a.Created) })
	return out, nil
}

// checkSkips refuses SkipSnapshots that name nothing to skip.
func checkSkips(cfg *config.DillConfig, r Request) error {
	for _, name := range r.SkipSnapshots {
		if s := cfg.Services[name]; s == nil || s.Snapshot == nil {
			return &Error{Reason: ReasonInvalidRequest, Detail: "SkipSnapshots names a service without a snapshot: " + name}
		}
	}
	return nil
}

// Why a safety save is left out.
const (
	unknownData      = "the current data is unknown after an earlier restore"
	skippedByRequest = "skipped for this request"
)

// snapshotSteps is what an Up does about the services it creates or replaces
// that have a snapshot block. A service is saved when the image its data was
// run with may not be the one it will run: that is not known of an image that
// is still to be pulled, or that is pulled every time.
func snapshotSteps(cfg *config.DillConfig, request Request, computed *plan.Plan, found observed) []SnapshotStep {
	var out []SnapshotStep
	for i, change := range computed.Changes {
		s := cfg.Services[change.Service]
		if s == nil || s.Snapshot == nil || change.Kind != plan.KindCreate && change.Kind != plan.KindRecreate {
			continue
		}
		if id := request.Restore[change.Service]; id != "" {
			l := found.left[change.Service]
			safety := SnapshotStep{Service: change.Service, Action: SnapshotSave, Host: s.Snapshot.Host, Kind: SnapshotSafety}
			switch {
			case l != nil && l.restore:
				safety.Action, safety.Detail = SnapshotSkip, unknownData
			case slices.Contains(request.SkipSnapshots, change.Service):
				safety.Action, safety.Detail = SnapshotSkip, skippedByRequest
			default:
				safety.WhileRunning = s.Snapshot.WhileRunning()
			}
			step := SnapshotStep{Service: change.Service, Action: SnapshotRestore, Host: s.Snapshot.Host, SnapshotID: id,
				Stops: found.stops[change.Service], SharedWith: found.shared[change.Service]}
			if record, ok := found.records[id]; ok {
				step.Created, step.ImageID = record.Created, record.ImageID
			}
			out = append(out, safety, step)
			continue
		}
		current := found.lastImages[change.Service]
		if change.Kind == plan.KindRecreate {
			current = ""
			if i < len(found.live) && found.live[i].Live != nil {
				current = found.live[i].Live.ImageID
			}
		}
		next := found.created[change.Service]
		step := SnapshotStep{Service: change.Service, Action: SnapshotSave, Host: s.Snapshot.Host}
		switch {
		case current == "" || next != "" && strings.TrimPrefix(next, "sha256:") == strings.TrimPrefix(current, "sha256:") &&
			cmp.Or(pullPolicy(request), s.PullPolicy) != string(PullAlways):
			step.Action, step.Detail = SnapshotNotNeeded, notNeeded
			if current == "" {
				step.Detail = noEarlierImage
			}
		case slices.Contains(request.SkipSnapshots, change.Service):
			step.Action = SnapshotSkip
		default:
			step.WhileRunning = s.Snapshot.WhileRunning()
			if !step.WhileRunning {
				step.SharedWith = found.shared[change.Service]
			}
		}
		out = append(out, step)
	}
	slices.SortStableFunc(out, func(a, b SnapshotStep) int { return cmp.Compare(a.Service, b.Service) })
	return out
}

// snapshotChecks fails a save that needs a running service which is not, and
// a service that would be started beside a command left running. It reports a
// save the request may end before its own timeout does.
func snapshotChecks(cfg *config.DillConfig, request Request, steps []SnapshotStep, computed *plan.Plan, found observed) []Check {
	var out []Check
	add := func(service string, status CheckStatus, detail, remedy string) {
		out = append(out, Check{ID: CheckSnapshot, Status: status,
			Resource: Resource{Kind: Snapshot, Name: service, Service: service}, Detail: detail, Remedy: remedy})
	}
	bound := cmp.Or(request.Timeout, defaultTimeout)
	saving := map[string]bool{}
	restoreChecks(request, steps, found, add)
	for _, step := range steps {
		if step.Action != SnapshotSave && step.Action != SnapshotRestore {
			continue
		}
		saving[step.Service] = true
		if step.Action == SnapshotSave && step.WhileRunning && !found.runs[step.Service] {
			add(step.Service, CheckFail, "service "+step.Service+" saves its data while running and is not running",
				"start it first, or skip this service's snapshot")
		}
		// The answer covers a restore and its safety save, so it is given once.
		// Skipping would only leave out the safety save.
		if step.Host != "" && step.Kind != SnapshotSafety {
			skip, allow := "skip this service's snapshot", "configure it on the host, or skip this service's snapshot"
			if step.Action == SnapshotRestore {
				skip, allow = "see that the host can run it", "allow it on the host, to save and to restore"
			}
			switch allowed, asked := found.allowed[step.Service]; {
			case !asked:
				add(step.Service, CheckFail, fmt.Sprintf("this host runs no host commands, so %q cannot run", step.Host), skip)
			case allowed == runnerFailed:
				add(step.Service, CheckFail, fmt.Sprintf("could not check host command %q", step.Host), skip)
			case allowed == runnerRefused:
				add(step.Service, CheckFail, fmt.Sprintf("host command %q is not allowed for this stack", step.Host), allow)
			}
		}
		if t := cfg.Services[step.Service].Snapshot.Timeout; t != nil && time.Duration(*t)*time.Second > bound {
			add(step.Service, CheckUnknown, fmt.Sprintf("the %s of service %s may take %s, but the request's Timeout of %s ends it first",
				step.Action, step.Service, time.Duration(*t)*time.Second, bound), "give the request a longer Timeout")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found.removalLeft)) {
		if saving[name] {
			add(name, CheckUnknown, "an earlier removal of a stored snapshot of service "+name+" has to be proven ended before its data is saved or restored", "")
		}
	}
	for _, name := range removalServices(cfg) {
		if core.RemovalKeepsInData(cfg, found.stack, name) {
			add(name, CheckUnknown, "everything the remove command of service "+name+" mounts is the service's own data, which is read-only to it: copies kept there cannot be removed", "")
		}
	}
	// A save stops what was left behind before it runs.
	for _, change := range computed.Changes {
		l := found.left[change.Service]
		switch {
		case l != nil && l.restore && change.Kind != plan.KindRemove:
			if status, text, remedy := unknownCheck(request, l); status != "" {
				add(change.Service, status, text, remedy)
			}
		case l == nil || change.Kind == plan.KindRemove || l.stopped:
		case l.acknowledged:
			add(change.Service, CheckUnknown, "the "+l.ran()+" of an acknowledged request is told to stop before service "+change.Service+" is started", "")
		case !saving[change.Service]:
			add(change.Service, CheckFail, l.refusal(found.stack).Error(), "see that the "+l.ran()+" has ended")
		}
	}
	return out
}

// mounted is the volumes and bound paths a workload mounts.
func mounted(service *config.Service, stack string) []string {
	mounts, err := service.NormalizedVolumes()
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range mounts {
		switch {
		case m.Type == "volume":
			out = append(out, "volume:"+m.EngineName(stack))
		case m.Type == "bind":
			out = append(out, "bind:"+m.Source)
		}
	}
	return out
}

// observeSnapshots reads what the steps of a plan need from the engine and the
// records. A stack without a snapshot block costs only the look for what an
// earlier save left behind.
func (h *Host) observeSnapshots(ctx context.Context, engine orchestrator.Engine, engineID string, ev *evaluated, computed *core.Plan, out *observed) error {
	cfg, stack := ev.cfg, ev.stack
	var services []string
	for _, change := range computed.Changes {
		if change.Kind != plan.KindRemove {
			services = append(services, change.Service)
		}
	}
	var err error
	out.stack = stack
	if out.left, err = h.leftovers(ctx, engine, engineID, stack, services); err != nil {
		return err
	}
	names := cfg.SnapshotServices()
	if len(names) == 0 {
		return nil
	}
	file, err := h.readSnapshots(engineID, stack)
	if err != nil {
		return err
	}
	if err := restorable(cfg, ev.request, file); err != nil {
		return err
	}
	out.records = map[string]SnapshotRecord{}
	for _, record := range file.Records {
		out.records[record.ID] = record
	}
	out.lastImages = file.Images
	if err := h.observeRemovals(ctx, engine, stack, cfg, file, out); err != nil {
		return err
	}
	running := map[string]bool{}
	read := func(name string) (bool, error) {
		if is, ok := running[name]; ok {
			return is, nil
		}
		status, err := engine.ServiceStatus(ctx, cfg.Services[name].EffectiveContainerName(stack, name))
		if err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			return false, err
		}
		running[name] = err == nil && status != nil && status.State == "running"
		return running[name], nil
	}
	out.allowed, out.stops, out.anonymous = map[string]runnerAnswer{}, map[string][]string{}, map[string]bool{}
	for _, change := range computed.Changes {
		out.anonymous[change.Service] = len(change.Kept) > 0
	}
	out.runs, out.shared = map[string]bool{}, map[string][]string{}
	for _, name := range names {
		s := cfg.Services[name]
		if out.runs[name], err = read(name); err != nil {
			return err
		}
		if marker, err := orchestrator.RemovalMarker(ctx, engine, stack, name); err != nil {
			return err
		} else if marker != nil {
			if out.removalLeft == nil {
				out.removalLeft = map[string]bool{}
			}
			out.removalLeft[name] = true
		}
		if s.Snapshot.Host != "" && h.snapshots != nil {
			op := SnapshotOperationSave
			if ev.request.Restore[name] != "" {
				op = SnapshotOperationRestore
			}
			allowed, err := h.snapshots.Allowed(ctx, s.Snapshot.Host, stack, op)
			// A restore with the current data saved first takes both.
			if op == SnapshotOperationRestore && err == nil && allowed && !slices.Contains(ev.request.SkipSnapshots, name) {
				allowed, err = h.snapshots.Allowed(ctx, s.Snapshot.Host, stack, SnapshotOperationSave)
			}
			switch {
			case err != nil:
				out.allowed[name] = runnerFailed
			case !allowed:
				out.allowed[name] = runnerRefused
			default:
				out.allowed[name] = runnerAllowed
			}
		}
		data := mounted(s, stack)
		if s.Snapshot.Host == "" {
			data = append(data, mounted(s.Snapshot.Workload(), stack)...)
		}
		var stops []string
		if ev.request.Restore[name] != "" {
			stops = dependentsOf(cfg, name)
			for _, other := range stops {
				is, err := read(other)
				if err != nil {
					return err
				}
				if is {
					out.stops[name] = append(out.stops[name], cfg.Services[other].EffectiveContainerName(stack, other))
				}
			}
		}
		for _, other := range slices.Sorted(maps.Keys(cfg.Services)) {
			if other == name || slices.Contains(stops, other) || !slices.ContainsFunc(mounted(cfg.Services[other], stack), func(source string) bool {
				return slices.Contains(data, source)
			}) {
				continue
			}
			is, err := read(other)
			if err != nil {
				return err
			}
			if is {
				out.shared[name] = append(out.shared[name], cfg.Services[other].EffectiveContainerName(stack, other))
			}
		}
	}
	return nil
}

// runnerAnswer is what the runner said of a command's name.
type runnerAnswer int

const (
	runnerAllowed runnerAnswer = iota + 1
	runnerRefused
	runnerFailed
)

// settleRecord notes what became of a save that an earlier request left.
func (r *snapshotRecords) settleRecord(id string, state HostRunState) error {
	return r.change(func(f *snapshotFile) {
		for i := range f.Records {
			record := &f.Records[i]
			if record.ID != id || record.State != SnapshotSaving && record.State != SnapshotUnknown {
				continue
			}
			switch state {
			case HostSucceeded:
				record.State = SnapshotSaved
			case HostFailed, HostStopped, HostNotStarted:
				record.State = SnapshotFailed
			default:
				record.State = SnapshotUnknown
			}
		}
	})
}

// dependentsOf are the services that depend on one, directly or through others.
func dependentsOf(cfg *config.DillConfig, name string) []string {
	found := map[string]bool{name: true}
	for again := true; again; {
		again = false
		for other, s := range cfg.Services {
			if !found[other] && slices.ContainsFunc(s.DependsOn, func(d string) bool { return found[d] }) {
				found[other], again = true, true
			}
		}
	}
	delete(found, name)
	return slices.Sorted(maps.Keys(found))
}

// snapshotRecords is the records one Apply writes. It is core's recorder.
type snapshotRecords struct {
	a  *applyRun
	mu sync.Mutex // the file is read, changed and written whole
}

func (r *snapshotRecords) change(f func(*snapshotFile)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	if err != nil {
		return err
	}
	f(&file)
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	if applyHook != nil {
		applyHook("snapshot-record")
	}
	if err := r.a.h.state.WriteSnapshots(r.a.engineID, r.a.stack, data); err != nil {
		return journalError(err)
	}
	return nil
}

func (r *snapshotRecords) LastImage(service string) (string, error) {
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	return file.Images[service], err
}

func (r *snapshotRecords) Saving(service, imageID string) (string, error) {
	sum := sha256.Sum256([]byte(r.a.req.RequestID + "\x00" + service + "\x00save"))
	id := hex.EncodeToString(sum[:16])
	// The journal first: a record the journal does not name is not written.
	var started error
	r.a.with(func() {
		// The item of the plan is named for the service until there is an ID.
		it := r.a.byKey[key(Snapshot, service)]
		if it == nil {
			it = r.a.addItem(Resource{Kind: Snapshot, Name: service, Service: service}, VerbSave)
		}
		delete(r.a.byKey, key(Snapshot, service))
		it.res.Resource.Name = id
		r.a.byKey[key(Snapshot, id)] = it
		it.res.ImageID = imageID
		started = r.a.start(it)
	})
	if started != nil {
		return "", started
	}
	kind := SnapshotUpdate
	if r.a.req.Request.Restore[service] != "" {
		kind = SnapshotSafety
	}
	// One whose place cannot be told is saved all the same, and never removed.
	place := r.a.h.place(r.a.ev.cfg, r.a.stack, service)
	err := r.change(func(f *snapshotFile) {
		f.Records = append(f.Records, SnapshotRecord{ID: id, Service: service, State: SnapshotSaving, Kind: kind,
			Created: time.Now().UTC(), RequestID: r.a.req.RequestID, ImageID: imageID,
			Host: r.a.ev.cfg.Services[service].Snapshot.Host, Place: place})
	})
	if err != nil {
		r.a.with(func() {
			it := r.a.byKey[key(Snapshot, id)]
			it.res.Stopped = true // it never ran
			r.a.fail(it, ReasonStateUnavailable, err)
		})
		return "", err
	}
	// Before the command, and so before anything is changed.
	gone, err := r.holdImage(service, id, imageID)
	if err != nil {
		why := r.a.text(fmt.Errorf("cannot tag its image to keep it: %w", err))
		// The save fails like any other, and its record says so.
		_ = r.Saved(service, id, core.SnapshotFailed, why, true)
		return "", errors.New(why)
	}
	if gone {
		r.a.with(func() {
			r.a.byKey[key(Snapshot, id)].res.Detail = imageGone
			r.a.save()
		})
	}
	return id, nil
}

// Restarted goes on whichever of the service's save and restore failed.
func (r *snapshotRecords) Restarted(service string, back bool, down []string) {
	r.a.with(func() {
		for _, it := range r.a.items {
			if it.res.Resource.Kind != Snapshot || it.res.Resource.Service != service ||
				it.res.State != ResourceFailed && it.res.State != ResourceUnknown {
				continue
			}
			it.res.Restarted = back
			if len(down) > 0 {
				// The names come last, and are not what is cut.
				names := cut("; not started again: "+strings.Join(down, ", "), MaxDetailBytes)
				it.res.Detail = cut(it.res.Detail, MaxDetailBytes-len(names)) + names
			}
		}
		r.a.save()
	})
}

func (r *snapshotRecords) Saved(service, id string, state core.SnapshotState, detail string, stopped bool) error {
	err := r.change(func(f *snapshotFile) {
		given := 0
		for i := len(f.Records) - 1; i >= 0; i-- {
			record := &f.Records[i]
			if record.Service != service {
				continue
			}
			if record.ID == id {
				record.State = SnapshotState(state)
			}
			if record.State == SnapshotFailed || record.State == SnapshotUnknown {
				if given++; given > maxSnapshotsGivenUp {
					f.Records = slices.Delete(f.Records, i, i+1)
				}
			}
		}
	})
	// After the record says so. An unknown save may still be one to restore.
	if keeper, ok := r.a.engine.(orchestrator.ImageKeeper); ok && err == nil && state == core.SnapshotFailed {
		releaseImage(context.Background(), keeper, orchestrator.SnapshotImageRepository(r.a.stack, service)+":"+id)
	}
	r.a.with(func() {
		it := r.a.byKey[key(Snapshot, id)]
		if it != nil {
			// Before the state, which is what writes the journal.
			it.res.Stopped = stopped
		}
		switch {
		case it == nil:
		case err != nil:
			r.a.fail(it, ReasonStateUnavailable, err)
		case state == core.SnapshotSaved:
			r.a.done(it)
		default:
			r.a.fail(it, ReasonSnapshotFailed, errors.New(detail))
			if state == core.SnapshotUnknown {
				it.res.State = ResourceUnknown
				r.a.save()
			}
		}
	})
	return err
}

// Why a save did not have to run.
const (
	notNeeded      = "the image did not change"
	noEarlierImage = "no earlier image is recorded"
)

func (r *snapshotRecords) NotNeeded(service string) {
	r.a.with(func() {
		if it := r.a.byKey[key(Snapshot, service)]; it != nil && it.res.State == ResourceNotAttempted {
			r.a.settled(it, ResourceNotNeeded, notNeeded)
		}
	})
}

// expired marks the saved snapshots of a service that are past what it keeps,
// and returns their IDs. Each kind is counted by itself. The newest saved one
// of a kind never is, nor one of held.
func expired(records []SnapshotRecord, service string, keep config.SnapshotKeep, now time.Time, held ...string) []string {
	var out []string
	counts := map[SnapshotKind]int{}
	for i := len(records) - 1; i >= 0; i-- { // appended in order, so newest first
		record := &records[i]
		if record.Service != service || record.State != SnapshotSaved {
			continue
		}
		kind := cmp.Or(record.Kind, SnapshotUpdate)
		counts[kind]++
		saved := counts[kind]
		if saved == 1 || slices.Contains(held, record.ID) {
			continue
		}
		if keep.Count > 0 && saved > keep.Count ||
			keep.Age != nil && now.Sub(record.Created) > time.Duration(*keep.Age)*time.Second {
			record.State = SnapshotExpired
			out = append(out, record.ID)
		}
	}
	return out
}

// tidySnapshots runs after a deployment that succeeded: it notes the image each
// service with a snapshot block now runs, and marks what has expired.
func (a *applyRun) tidySnapshots(ctx context.Context, engine orchestrator.Engine) {
	names := a.ev.cfg.SnapshotServices()
	images := map[string]string{}
	for _, name := range names {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.timeout)
		live, err := engine.InspectConfig(c, a.ev.cfg.Services[name].EffectiveContainerName(a.stack, name))
		cancel()
		if err == nil && live != nil && live.ImageID != "" {
			images[name] = live.ImageID
		}
	}
	gone := map[string]string{} // ID: service
	records := &snapshotRecords{a: a}
	err := records.change(func(f *snapshotFile) {
		if f.Images == nil {
			f.Images = map[string]string{}
		}
		maps.Copy(f.Images, images)
		for _, name := range names {
			for _, id := range expired(f.Records, name, a.ev.cfg.Services[name].Snapshot.Keep, time.Now(),
				held(a.req.Request, f.Restores)...) {
				gone[id] = name
			}
		}
	})
	if err != nil {
		return // what was saved stays recorded
	}
	a.with(func() {
		for _, id := range slices.Sorted(maps.Keys(gone)) {
			it := a.addItem(Resource{Kind: Snapshot, Name: id, Service: gone[id]}, VerbKeep)
			a.settled(it, ResourceKept, "expired, still stored")
		}
	})
}
