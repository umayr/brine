package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
)

// DataUnknown is a service whose data a restore left unknown.
type DataUnknown struct {
	Service string
	// SnapshotID and RequestID are of the restore that left it so, when known.
	SnapshotID string `json:",omitempty"`
	RequestID  string `json:",omitempty"`
	// Restored means that restore's command succeeded. ServiceCreated means the
	// service has a container that may have written since that restore, so it
	// cannot be run again: it was created on the restored data, or this host has
	// no record of the restore to say that it was not.
	Restored       bool `json:",omitempty"`
	ServiceCreated bool `json:",omitempty"`
}

func dataUnknown(left map[string]*leftover) []DataUnknown {
	var out []DataUnknown
	for _, name := range slices.Sorted(maps.Keys(left)) {
		if l := left[name]; l.restore {
			out = append(out, DataUnknown{Service: name, SnapshotID: l.snapshotID, RequestID: l.requestID,
				Restored: l.restored, ServiceCreated: l.exists})
		}
	}
	return out
}

// held are the snapshots that do not expire: those a request restores, and
// those a service with unknown data may still need.
func held(request Request, notes map[string]*restoreNote) []string {
	out := slices.Collect(maps.Values(request.Restore))
	for _, note := range notes {
		out = append(out, note.SnapshotID, note.Safety)
	}
	return out
}

// restoreNote says the data of a service is unknown: from before a restore
// touches it until its container exists again, or the data is accepted.
type restoreNote struct {
	RunID      string `json:"runId"`
	SnapshotID string `json:"snapshotId"`
	RequestID  string `json:"requestId"`
	Host       string `json:"host,omitempty"`
	// Marked means the mark was made. A note without it and without a mark is
	// of a request that ended before it touched anything.
	Marked bool `json:"marked,omitempty"`
	// Restored means the command succeeded. It is noted before the service is
	// created, so that a container that may have written is told from none.
	Restored bool `json:"restored,omitempty"`
	// Stopped means nothing of the run is left running.
	Stopped bool `json:"stopped,omitempty"`
	// Safety is the snapshot saved before the first attempt that marked the
	// data. It is kept through retries and does not expire while marked.
	Safety string `json:"safety,omitempty"`
}

// checkRestore refuses a Restore or AcceptData that names what the recipe
// cannot do it to. What the records say is checked when they are read.
func checkRestore(cfg *config.DillConfig, r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	for _, name := range r.AcceptData {
		if cfg.Services[name] == nil {
			return refuse("AcceptData names a service the recipe does not have: " + name)
		}
	}
	deployed := deployedServices(cfg, r)
	for _, name := range slices.Sorted(maps.Keys(r.Restore)) {
		s := cfg.Services[name]
		switch {
		case s == nil || s.Snapshot == nil:
			return refuse("Restore names a service without a snapshot: " + name)
		case !deployed[name]:
			return refuse("Restore names a service that is not deployed: " + name)
		case slices.Contains(r.AcceptData, name):
			return refuse("service " + name + " is both restored and accepted")
		case s.Snapshot.Host == "" && s.Snapshot.Restore == nil:
			return refuse("the snapshot block of service " + name + " has no restore command")
		case r.Images[name] == "":
			return refuse("Images needs the image of restored service " + name)
		case s.NetworkOwner != "" || slices.ContainsFunc(slices.Collect(maps.Values(cfg.Services)), func(o *config.Service) bool { return o.NetworkOwner == name }):
			return &Error{Reason: ReasonUnsupported, Detail: "a service that shares a network namespace cannot be restored: " + name}
		}
	}
	return nil
}

// restores is what core is to restore.
func restores(r Request) map[string]core.Restore {
	if len(r.Restore) == 0 {
		return nil
	}
	out := map[string]core.Restore{}
	for name, id := range r.Restore {
		out[name] = core.Restore{SnapshotID: id, SkipSafety: slices.Contains(r.SkipSnapshots, name)}
	}
	return out
}

func accepting(r Request) map[string]bool {
	out := map[string]bool{}
	for _, name := range r.AcceptData {
		out[name] = true
	}
	return out
}

// restorable refuses a snapshot that cannot be restored as asked.
func restorable(cfg *config.DillConfig, r Request, file snapshotFile) error {
	for _, name := range slices.Sorted(maps.Keys(r.Restore)) {
		refuse := func(why string) error {
			return &Error{Reason: ReasonInvalidRequest, Detail: "restoring service " + name + ": " + why}
		}
		i := slices.IndexFunc(file.Records, func(s SnapshotRecord) bool { return s.ID == r.Restore[name] && s.Service == name })
		if i < 0 {
			return refuse("it has no such snapshot")
		}
		record := file.Records[i]
		switch {
		case record.State == SnapshotRemoved:
			return refuse("the snapshot was removed")
		case record.State == SnapshotRemoving || record.State == SnapshotRemoveFailed:
			return refuse("its removal was started, or about to start, so its data may be incomplete")
		case record.State != SnapshotSaved && record.State != SnapshotExpired:
			return refuse("the snapshot is " + string(record.State) + ", not saved")
		case record.Host != cfg.Services[name].Snapshot.Host:
			return refuse("the snapshot was saved another way than the snapshot block says now")
		case record.ImageID == "" || strings.TrimPrefix(r.Images[name], "sha256:") != strings.TrimPrefix(record.ImageID, "sha256:"):
			return refuse("update it on the image the snapshot was taken with: " + record.ImageID)
		}
	}
	return nil
}

// restoreChecks are what a plan says about restores and unknown data.
func restoreChecks(request Request, steps []SnapshotStep, found observed, add func(string, CheckStatus, string, string)) {
	skipped := map[string]bool{}
	for _, step := range steps {
		if step.Kind == SnapshotSafety {
			skipped[step.Service] = step.Action == SnapshotSkip
		}
		if step.Action != SnapshotRestore {
			continue
		}
		name := step.Service
		if skipped[name] {
			text := "the current data of " + name + " is not saved before restoring " + step.SnapshotID +
				": if the restore fails there is no way back to it"
			if l := found.left[name]; l != nil && l.restore {
				text = "the current data of " + name + " is unknown and is not saved"
				if l.safety != "" {
					text += "; the data before the first attempt is snapshot " + l.safety
				}
			}
			add(name, CheckUnknown, text, "")
		}
		if len(step.SharedWith) > 0 {
			add(name, CheckFail, "containers that keep running mount what service "+name+" mounts: "+strings.Join(step.SharedWith, ", "), "stop them")
		}
		if found.anonymous[name] {
			add(name, CheckFail, "service "+name+" keeps data in an anonymous volume, which a restore would leave behind", "give it a named volume")
		}
	}
}

// restoreRun names a restore's run, with its host command when it has one.
func restoreRun(l *leftover) string {
	if l.command == "" {
		return "restore run " + l.runID
	}
	return fmt.Sprintf("restore run %s by host command %q", l.runID, l.command)
}

// unproven is why a restore is not run again over one that may still write.
func unproven(l *leftover) string {
	return restoreRun(l) + " of " + l.service + " cannot be proven to have stopped, so no other restore of it is run. " +
		"Once you know it has ended, accept the data as it is; a restore after that saves the current data first like any other"
}

// written is why a restore is not run again over a container that may have
// written since the last one.
func written(l *leftover) string {
	if !l.recorded {
		return "the data of " + l.service + " is marked unknown, and this host has no record of the restore that marked it, " +
			"so the service's container may have written since. Accept the data as it is; a restore after that saves the current data first"
	}
	return "the data of " + l.service + " is marked unknown, but its restore of " + l.snapshotID +
		" succeeded and its container was created before the request was interrupted. The container may have written since. " +
		"Accept the data as it is; restoring again would discard those writes"
}

// unknownCheck is what a plan says of a service whose data is unknown. status
// is "" for no check: a restore that may run.
func unknownCheck(request Request, l *leftover) (status CheckStatus, text, remedy string) {
	name := l.service
	_, restoring := request.Restore[name]
	accepting := slices.Contains(request.AcceptData, name)
	switch {
	case !l.stopped && !l.acknowledged && (restoring || accepting):
		return CheckFail, "a restore of " + name + " may still be running (" + restoreRun(l) + ")", "acknowledge its request once it has ended"
	case accepting && !l.stopped:
		return CheckUnknown, restoreRun(l) + " of an acknowledged request is told to stop before the data of " + name + " is accepted", ""
	case accepting:
		return CheckUnknown, "the data of " + name + " is accepted as it is, after the restore of " + l.snapshotID, ""
	case restoring && l.exists:
		return CheckFail, written(l), "start " + name + ", accepting the data as it is"
	// A container still running can be stopped, and so can a command the runner
	// says is running. One it cannot answer for proves nothing.
	case restoring && !l.stopped && l.container == "" && l.state != HostRunning:
		return CheckFail, unproven(l), "start or update " + name + ", accepting the data as it is"
	case restoring && !l.stopped:
		return CheckUnknown, "the earlier " + restoreRun(l) + " of " + name + " is told to stop first; this restore is refused if it cannot be proven stopped", ""
	case restoring:
		return "", "", ""
	case l.exists:
		return CheckFail, written(l), "start " + name + ", accepting the data as it is"
	case l.restored:
		return CheckFail, "the data of " + name + " is marked unknown; its restore of " + l.snapshotID +
			" succeeded and the service was not created, so nothing has written since", "update " + name + " on the image the snapshot was taken with, accepting the data as it is, or restore again"
	}
	return CheckFail, "the data of " + name + " is unknown after a restore of " + l.snapshotID,
		"restore it again, restore the snapshot saved before it, or accept the data as it is"
}

// The host is core's recorder of restores too.
var _ core.RestoreRecorder = (*snapshotRecords)(nil)

func (r *snapshotRecords) Unknown(service string) (bool, error) {
	file, err := r.a.h.readSnapshots(r.a.engineID, r.a.stack)
	note := file.Restores[service]
	return note != nil && note.Marked, err
}

func restoreKey(service string) string { return key(Snapshot, "restore:"+service) }

func (r *snapshotRecords) Restoring(service, snapshotID, imageID string) (string, error) {
	sum := sha256.Sum256([]byte(r.a.req.RequestID + "\x00" + service + "\x00restore"))
	id := hex.EncodeToString(sum[:16])
	var started error
	r.a.with(func() {
		if it := r.a.byKey[restoreKey(service)]; it != nil {
			started = r.a.start(it)
		}
	})
	if started != nil {
		return "", started
	}
	err := r.change(func(f *snapshotFile) {
		if f.Restores == nil {
			f.Restores = map[string]*restoreNote{}
		}
		earlier := f.Restores[service]
		note := &restoreNote{RunID: id, SnapshotID: snapshotID, RequestID: r.a.req.RequestID,
			Host: r.a.ev.cfg.Services[service].Snapshot.Host}
		if earlier != nil && earlier.Marked {
			note.Marked, note.Safety = true, earlier.Safety
		} else {
			for _, record := range f.Records {
				if record.Service == service && record.RequestID == note.RequestID && record.Kind == SnapshotSafety && record.State == SnapshotSaved {
					note.Safety = record.ID
				}
			}
		}
		f.Restores[service] = note
		// A service left without a container still has this data.
		if imageID != "" {
			if f.Images == nil {
				f.Images = map[string]string{}
			}
			f.Images[service] = imageID
		}
	})
	if err != nil {
		r.finished(service, ResourceFailed, r.a.text(err), true) // it never ran
	}
	return id, err
}

func (r *snapshotRecords) Marked(service string) error {
	return r.change(func(f *snapshotFile) {
		if note := f.Restores[service]; note != nil {
			note.Marked = true
		}
	})
}

// finished ends the restore's item of the result.
func (r *snapshotRecords) finished(service string, state ResourceState, text string, stopped bool) {
	r.a.with(func() {
		if it := r.a.byKey[restoreKey(service)]; it != nil {
			it.res.Stopped = stopped
			if state == ResourceDone {
				r.a.done(it)
				return
			}
			r.a.fail(it, ReasonSnapshotFailed, errors.New(text))
			it.res.State = state
			r.a.save()
		}
	})
}

func (r *snapshotRecords) Restored(service string) error {
	err := r.change(func(f *snapshotFile) {
		note := f.Restores[service]
		if note == nil {
			return
		}
		note.Restored, note.Stopped = true, true
		for _, record := range f.Records {
			if record.ID == note.SnapshotID && record.ImageID != "" {
				if f.Images == nil {
					f.Images = map[string]string{}
				}
				f.Images[service] = record.ImageID
			}
		}
	})
	if err == nil {
		r.finished(service, ResourceDone, "", true)
	}
	return err
}

func (r *snapshotRecords) Created(service string) error {
	return r.change(func(f *snapshotFile) { delete(f.Restores, service) })
}

func (r *snapshotRecords) Abandoned(service, detail string, known bool) error {
	r.finished(service, ResourceFailed, detail, true)
	return r.change(func(f *snapshotFile) {
		if known {
			delete(f.Restores, service)
		} else if note := f.Restores[service]; note != nil {
			note.Stopped = true
		}
	})
}

func (r *snapshotRecords) Failed(service string, state core.SnapshotState, detail string, stopped bool) {
	result := ResourceFailed
	if state == core.SnapshotUnknown {
		result = ResourceUnknown
	}
	r.finished(service, result, detail, stopped)
	// One that cannot be written leaves the note as it was: the data stays
	// unknown either way.
	_ = r.change(func(f *snapshotFile) {
		if note := f.Restores[service]; note != nil {
			note.Stopped = stopped
		}
	})
}

// accept takes a service's data as it is: its mark and note go.
func (a *applyRun) accept(ctx context.Context, engine any, l *leftover) error {
	if err := a.removeMark(ctx, engine, l); err != nil {
		return err
	}
	return (&snapshotRecords{a: a}).Created(l.service)
}
