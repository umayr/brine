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

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/coordination"
	"github.com/umayr/dill/internal/orchestrator"
	"github.com/umayr/dill/internal/plan"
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
}

// SnapshotStep is a save an Up would run, or was told to skip.
type SnapshotStep struct {
	Service string
	// Skipped means the request named the service in SkipSnapshots.
	Skipped bool
	// WhileRunning means the service is not stopped for the save.
	WhileRunning bool
	// SharedWith are the other running containers of the stack that mount what
	// this service or its snapshot mounts. Stopping the service does not stop
	// them.
	SharedWith []string `json:",omitempty"`
}

// maxSnapshotsGivenUp is how many failed and unknown records a service keeps.
const maxSnapshotsGivenUp = 100

type snapshotFile struct {
	Records []SnapshotRecord `json:"records"`
	// Images is the image ID each service was last run with, for one that has
	// no container to say.
	Images map[string]string `json:"images,omitempty"`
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
		if out[i].State != SnapshotSaving {
			continue
		}
		// One whose request is over is not being saved any more.
		record, err := h.state.Lookup(ctx, out[i].RequestID)
		if err != nil || record.Phase != coordination.PhaseRunning {
			out[i].State = SnapshotUnknown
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

// snapshotSteps is what an Up would save. A service is saved when the image its
// data was run with is not the one it would be created from, which may not be
// known yet for an image still to be pulled.
func snapshotSteps(cfg *config.DillConfig, request Request, computed *plan.Plan, found observed) []SnapshotStep {
	var out []SnapshotStep
	for i, change := range computed.Changes {
		s := cfg.Services[change.Service]
		if s == nil || s.Snapshot == nil || change.Kind != plan.KindCreate && change.Kind != plan.KindRecreate {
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
		if current == "" || next != "" && strings.TrimPrefix(next, "sha256:") == strings.TrimPrefix(current, "sha256:") {
			continue
		}
		step := SnapshotStep{Service: change.Service, WhileRunning: s.Snapshot.WhileRunning(),
			Skipped: slices.Contains(request.SkipSnapshots, change.Service)}
		if !step.WhileRunning {
			step.SharedWith = found.shared[change.Service]
		}
		out = append(out, step)
	}
	slices.SortFunc(out, func(a, b SnapshotStep) int { return cmp.Compare(a.Service, b.Service) })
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
	for _, step := range steps {
		if step.Skipped {
			continue
		}
		saving[step.Service] = true
		if step.WhileRunning && !found.runs[step.Service] {
			add(step.Service, CheckFail, "service "+step.Service+" saves its data while running and is not running",
				"start it first, or name it in SkipSnapshots")
		}
		if t := cfg.Services[step.Service].Snapshot.Timeout; t != nil && time.Duration(*t)*time.Second > bound {
			add(step.Service, CheckUnknown, fmt.Sprintf("the save of service %s may take %s, but the request's Timeout of %s ends it first",
				step.Service, time.Duration(*t)*time.Second, bound), "give the request a longer Timeout")
		}
	}
	// A save stops what was left behind before it runs.
	for _, change := range computed.Changes {
		if text := found.left[change.Service]; text != "" && change.Kind != plan.KindRemove && !saving[change.Service] {
			add(change.Service, CheckFail, text, "stop the snapshot container")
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
// records. A stack without a snapshot block costs nothing.
func (h *Host) observeSnapshots(ctx context.Context, engine orchestrator.Engine, engineID string, ev *evaluated, out *observed) error {
	cfg, stack := ev.cfg, ev.stack
	names := cfg.SnapshotServices()
	if len(names) == 0 {
		return nil
	}
	file, err := h.readSnapshots(engineID, stack)
	if err != nil {
		return err
	}
	out.lastImages = file.Images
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
	out.runs, out.shared, out.left = map[string]bool{}, map[string][]string{}, map[string]string{}
	for _, name := range names {
		s := cfg.Services[name]
		if out.runs[name], err = read(name); err != nil {
			return err
		}
		switch err := orchestrator.CheckSnapshotIdle(ctx, engine, stack, name); {
		case errors.Is(err, orchestrator.ErrSnapshotRunning):
			out.left[name] = err.Error()
		case err != nil:
			return err
		}
		data := append(mounted(s, stack), mounted(s.Snapshot.Workload(), stack)...)
		for _, other := range slices.Sorted(maps.Keys(cfg.Services)) {
			if other == name || !slices.ContainsFunc(mounted(cfg.Services[other], stack), func(source string) bool {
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
		it := r.a.addItem(Resource{Kind: Snapshot, Name: id, Service: service}, VerbSave)
		it.res.ImageID = imageID
		started = r.a.start(it)
	})
	if started != nil {
		return "", started
	}
	err := r.change(func(f *snapshotFile) {
		f.Records = append(f.Records, SnapshotRecord{ID: id, Service: service, State: SnapshotSaving,
			Created: time.Now().UTC(), RequestID: r.a.req.RequestID, ImageID: imageID})
	})
	if err != nil {
		r.a.with(func() { r.a.fail(r.a.byKey[key(Snapshot, id)], ReasonStateUnavailable, err) })
		return "", err
	}
	return id, nil
}

func (r *snapshotRecords) Saved(service, id string, state core.SnapshotState, detail string) error {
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
	r.a.with(func() {
		it := r.a.byKey[key(Snapshot, id)]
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

func (r *snapshotRecords) NotNeeded(string) {}

// expired marks the saved snapshots of a service that are past what it keeps,
// and returns their IDs. The newest saved one never is.
func expired(records []SnapshotRecord, service string, keep config.SnapshotKeep, now time.Time) []string {
	var out []string
	saved := 0
	for i := len(records) - 1; i >= 0; i-- { // appended in order, so newest first
		record := &records[i]
		if record.Service != service || record.State != SnapshotSaved {
			continue
		}
		saved++
		if saved == 1 {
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
			for _, id := range expired(f.Records, name, a.ev.cfg.Services[name].Snapshot.Keep, time.Now()) {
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
