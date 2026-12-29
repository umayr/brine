package hostdeploy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// Saved data is Dill's. A stack's snapshot blocks say what an update saves
// before it replaces a service; a restore puts one save back. Brine asks, shows
// what Dill answers and never restores by itself: only a person's review, or the
// API call that names the stack, sends one.

var (
	ErrSnapshotGone       = NamedForAPI("no_such_snapshot", NewNotSent("the host has no saved or expired snapshot of that service with that ID"))
	ErrForeignSnapshot    = NewNotSent("a go back restores only snapshots that Brine recorded this stack saving")
	ErrUnrecordedSnapshot = NamedForAPI("unrecorded_snapshot_not_confirmed", NewNotSent("Brine has no record of this stack saving a snapshot being restored; confirm that snapshot separately"))
	ErrRestoreBase        = NewNotSent("the deploy to restore onto cannot be run again")
	ErrImageMissing       = NewNotSent("the host does not have the image")
	ErrNotUnknown         = NewNotSent("Brine has no record that this service's data is unknown")
	ErrDataRequest        = NewNotSent("a restore, accepted data or a skipped save cannot go with this action")
	ErrRemovalRequest     = NewNotSent("expired snapshots are deleted only by a deploy, update or backup, never together with going back, a restore or accepted data")

	ErrDeleteDataRequest = NewNotSent("a stack's data is deleted only by a teardown that a person reviews")

	ErrRecreateRequest       = NewNotSent("only a person's deploy of the whole stack recreates every container")
	ErrRemoveServicesRequest = NewNotSent("only a deploy of the whole stack removes what left the stack file")
	ErrReplaceRequest        = NewNotSent("only a deploy of the stack that removes no service and restores no data takes over containers")
	// ErrReplaceByPerson is an API token, or Brine by itself, asking to take over.
	ErrReplaceByPerson = NamedForAPI("take_over_needs_person", NewNotSent("only a person, in the browser, takes over running containers"))
	// ErrOwnerOnly is a deployer asking for what destroys, overrides or takes.
	ErrOwnerOnly = NamedForAPI("owner_only", NewNotSent("only an owner may tear down, delete, restore or accept data, skip a save or take over"))
)

// RemovesServices reports whether the request removes the containers of
// services that are no longer in the recipe.
func (r *Record) RemovesServices() bool { return r.peek().GetPrune() }

// Recreates reports whether the request recreates every container.
func (r *Record) Recreates() bool { return r.peek().GetForceRecreate() }

// defaultWait is Dill's limit on a request that names none, which bounds a save.
const defaultWait = 5 * time.Minute

// SnapshotWait is the longest a save of the record's request can take.
func (r *Record) SnapshotWait() time.Duration {
	if t := r.peek().GetTimeout(); t != nil {
		return t.AsDuration()
	}
	return defaultWait
}

// Images are the images the request runs by service, when it names them.
func (r *Record) Images() map[string]string { return maps.Clone(r.peek().GetImages()) }

// Restores are the snapshots the request puts back, by service.
func (r *Record) Restores() map[string]string { return maps.Clone(r.peek().GetRestore()) }

// Accepts are the services whose data the request takes as it is.
func (r *Record) Accepts() []string { return slices.Clone(r.peek().GetAcceptData()) }

// DataAction is what a request that takes data as it is does: "Start fresh" for
// data the operator deleted, which saves nothing first, else "Use data as it
// is".
func (r *Record) DataAction() string {
	accepted, skipped := r.Accepts(), r.Skips()
	fresh := 0
	for _, service := range accepted {
		if slices.Contains(skipped, service) {
			fresh++
		}
	}
	switch fresh {
	case 0:
		return "Use data as it is"
	case len(accepted):
		return "Start fresh"
	}
	return "Start fresh and use data as it is"
}

// Skips are the services the request replaces without their save.
func (r *Record) Skips() []string { return slices.Clone(r.peek().GetSkipSnapshots()) }

// RemovesSnapshots reports whether the request deletes the expired snapshots its
// plan lists.
func (r *Record) RemovesSnapshots() bool { return r.peek().GetRemoveSnapshots() }

// SnapshotResult is what Dill reports of one save, restore, expiry or removal.
type SnapshotResult struct {
	Service string `json:"service"`
	// Operation is "save", "restore", "expire" or "remove".
	Operation string `json:"operation"`
	// State is saved, restored, expired, skipped, not needed, failed, unknown or
	// not attempted, and of a removal removing, removed, remove_failed,
	// remove_unknown, kept or not attempted: each is its own answer.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// ID is the snapshot's, once a save has started and for the others.
	ID string `json:"id,omitempty"`
	// Stopped and Restarted are Dill's proof that nothing of the command runs,
	// and that the service is running again after a failure. False is not known.
	Stopped   bool `json:"-"`
	Restarted bool `json:"-"`
}

// SnapshotWord is Brine's word for the state of a snapshot resource.
func SnapshotWord(verb, state string) string {
	// The words of a removal are those Dill lists the snapshot with.
	if verb == "remove" {
		switch state {
		case "running":
			return "removing"
		case "done":
			return "removed"
		case "failed", "unknown":
			return "remove_" + state
		}
	}
	switch state {
	case "done":
		if verb == "restore" {
			return "restored"
		}
		return "saved"
	case "not_needed":
		return "not needed"
	case "not_attempted":
		return "not attempted"
	}
	return state
}

// SnapshotResults lists the saves, restores, expiries and removals of the
// record's result.
func SnapshotResults(r *Record) []SnapshotResult {
	d := r.decoded
	if d == nil || !isStill(d.result, r.Result) {
		return snapshotsOf(ResultOf(r))
	}
	if kept := d.snapshots.Load(); kept != nil {
		return slices.Clone(*kept)
	}
	res := ResultOf(r)
	out := snapshotsOf(res)
	if res != nil {
		kept := slices.Clone(out)
		d.snapshots.Store(&kept)
	}
	return out
}

func snapshotsOf(result *agentapi.DeployResult) []SnapshotResult {
	var out []SnapshotResult
	for _, res := range result.GetResources() {
		if res.GetResource().GetKind() != "snapshot" {
			continue
		}
		x := SnapshotResult{Service: res.GetResource().GetService(), Operation: res.GetVerb(), State: SnapshotWord(res.GetVerb(), res.GetState()), Detail: res.GetDetail(),
			Stopped: res.GetStopped(), Restarted: res.GetRestarted()}
		// Dill reports an old snapshot passing the keep rule as one it kept,
		// which says nothing to a person.
		if x.Operation == "keep" && x.State == "kept" {
			x.Operation, x.State = "expire", "expired"
		}
		// Until a save starts Dill names its resource for the service.
		if name := res.GetResource().GetName(); name != x.Service {
			x.ID = name
		}
		out = append(out, x)
	}
	return out
}

// SaveFailed are the services whose save did not succeed, so the update stopped.
func SaveFailed(r *Record) []SnapshotResult {
	var out []SnapshotResult
	for _, x := range SnapshotResults(r) {
		if x.Operation == "save" && (x.State == "failed" || x.State == "unknown") {
			out = append(out, x)
		}
	}
	return out
}

// HeldByRemoval reports whether the host declined a save or a restore because an
// earlier removal of the service's snapshots may still be running. Dill has the
// one reason for this and for an earlier save, so its words tell them apart.
func HeldByRemoval(r *Record) bool {
	return r.Outcome == OutcomeDeclined && r.Reason == host.ReasonSnapshotFailed &&
		strings.Contains(ResultOf(r).GetDetail(), "an earlier removal of its stored snapshots is not settled")
}

// StuckRemoval is an expired snapshot whose removal did not succeed.
type StuckRemoval struct {
	SnapshotResult
	RequestID string
	At        time.Time
}

// StuckRemovals lists the snapshots on one host whose removal failed or ended
// unknown, by a stack's records, oldest first. One is over when a later request
// removed it, or when a later one that asked for removals succeeded and the
// recipe no longer had a remove command for the service, or a failed one that
// the plan no longer named. What the host listed after a later request is taken
// over all of that: any request can settle one on the host.
func StuckRemovals(records []*Record, host string) []StuckRemoval {
	sorted := slices.Clone(records)
	slices.SortStableFunc(sorted, func(a, b *Record) int { return a.CreatedAt.Compare(b.CreatedAt) })
	var stuck []StuckRemoval
	for _, r := range sorted {
		if r.Host != host || !r.Final() {
			continue
		}
		var removals []*agentapi.PlannedRemoval
		read := false // false too when the plan cannot be read
		if r.RemovesSnapshots() && r.Outcome == OutcomeSucceeded {
			removals, read = r.removals()
		}
		if read {
			stuck = slices.DeleteFunc(stuck, func(x StuckRemoval) bool {
				i := slices.IndexFunc(removals, func(p *agentapi.PlannedRemoval) bool { return p.GetService() == x.Service })
				if i < 0 {
					return true
				}
				p := removals[i]
				return x.State == "remove_failed" && p.GetWhy() == "" && p.GetWaiting() == 0 &&
					!slices.ContainsFunc(p.GetSnapshots(), func(s *agentapi.RemovableSnapshot) bool { return s.GetId() == x.ID })
			})
		}
		for _, x := range SnapshotResults(r) {
			if x.Operation != "remove" || x.State != "removed" && x.State != "remove_failed" && x.State != "remove_unknown" {
				continue
			}
			stuck = slices.DeleteFunc(stuck, func(s StuckRemoval) bool { return s.ID == x.ID })
			if x.State != "removed" {
				stuck = append(stuck, StuckRemoval{x, r.RequestID, r.CreatedAt})
			}
		}
		stuck = slices.DeleteFunc(stuck, func(x StuckRemoval) bool { return r.HostRemovals[x.ID] == "removed" })
		for i := range stuck {
			if r.HostRemovals[stuck[i].ID] == "remove_failed" {
				stuck[i].State = "remove_failed"
			}
		}
	}
	return stuck
}

// hostRemovals asks the host how it lists, after request r, the snapshots whose
// removal the stack's records leave failed or unknown. The host settles an
// unknown one before a save, a restore or another removal, and no result says
// so. Nil means there are none, or that the host could not say.
func (s *Service) hostRemovals(ctx context.Context, r *Record) map[string]string {
	records, err := s.Store.List(r.StackID)
	if err != nil {
		return nil
	}
	records = slices.DeleteFunc(records, func(o *Record) bool { return o.RequestID == r.RequestID })
	stuck := StuckRemovals(append(records, r), r.Host)
	if len(stuck) == 0 {
		return nil
	}
	c, err := s.Dir.Client(r.Host)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	list, err := listSnapshots(ctx, c, r.Stack)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, x := range list {
		if slices.ContainsFunc(stuck, func(s StuckRemoval) bool { return s.ID == x.GetId() }) {
			out[x.GetId()] = x.GetState()
		}
	}
	return out
}

// What a service was doing after its save failed. Running is Dill's word that
// the old container is back; down is what Brine read itself. An empty answer is
// not known.
const (
	ServiceRunning = "running"
	ServiceDown    = "down"
)

// afterSave says which services whose save failed are running again, and reads
// which of the others have no running container.
func (s *Service) afterSave(ctx context.Context, r *Record) map[string]string {
	failed := SaveFailed(r)
	if len(failed) == 0 {
		return nil
	}
	out := map[string]string{}
	unconfirmed := []string{}
	for _, f := range failed {
		out[f.Service] = ""
		if f.Restarted || startedAfterSave(r, f.Service) {
			out[f.Service] = ServiceRunning
		} else {
			unconfirmed = append(unconfirmed, f.Service)
		}
	}
	if len(unconfirmed) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), volumesTimeout)
	defer cancel()
	c, err := s.Dir.Client(r.Host)
	if err != nil {
		return out
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return out
	}
	for _, service := range unconfirmed {
		if !slices.ContainsFunc(list.GetContainers(), func(ct *agentapi.Container) bool {
			return ct.GetStack() == r.Stack && ct.GetLabels()["dill.service"] == service && ct.GetState() == "running"
		}) {
			out[service] = ServiceDown
		}
	}
	return out
}

// startedAfterSave reports that a save stopped the service and started it
// again, which its result says of the container.
func startedAfterSave(r *Record, service string) bool {
	return r.ActionName() == ActionSave && slices.ContainsFunc(ResultOf(r).GetResources(), func(x *agentapi.ResourceResult) bool {
		res := x.GetResource()
		return res.GetKind() == "container" && res.GetService() == service && x.GetVerb() == "restart" && x.GetState() == "done"
	})
}

// Unknown is a service whose data a restore left unknown.
type Unknown struct {
	Service string `json:"service"`
	// SnapshotID and RequestID are of the restore that left it so, when known,
	// and SafetyID of the copy saved before the first attempt.
	SnapshotID string `json:"snapshot_id,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	SafetyID   string `json:"safety_id,omitempty"`
	// SafetyUnread means the host could not be asked for that copy: none offered
	// does not mean there is none.
	SafetyUnread bool `json:"safety_unread,omitempty"`
	// Base is the deploy whose files and images that restore ran.
	Base string `json:"base,omitempty"`
	// Restored means the restore command succeeded, and ServiceCreated that the
	// service has a container that may have written since: it can only be run
	// on the data as it is.
	Restored       bool `json:"restored,omitempty"`
	ServiceCreated bool `json:"service_created,omitempty"`
	// MayBeWriting means Dill has not said that the restore command stopped.
	MayBeWriting bool `json:"may_be_writing,omitempty"`
	// FromHost means no record Brine has explains it: only the host names it.
	FromHost bool `json:"from_host,omitempty"`
}

// DataUnknown says whose data is unknown now, from a stack's records on one
// host. What the host answered after a request is taken over what its result
// lets Brine conclude.
func DataUnknown(records []*Record, host string) []Unknown {
	sorted := slices.Clone(records)
	slices.SortStableFunc(sorted, func(a, b *Record) int { return a.CreatedAt.Compare(b.CreatedAt) })
	known := map[string]Unknown{}
	for _, r := range sorted {
		if r.Host != host || r.State == StateReviewed || r.Fenced || r.Outcome == OutcomeDeclined {
			continue
		}
		restores, accepts := r.Restores(), r.Accepts()
		if r.Outcome == OutcomeSucceeded {
			// An up that succeeded started every service it names, which Dill
			// refuses for unknown data unless restored or accepted.
			if IsDeploy(r.ActionName()) && len(r.Services()) == 0 {
				clear(known)
			}
			for service := range restores {
				delete(known, service)
			}
			for _, service := range accepts {
				delete(known, service)
			}
			continue
		}
		if len(restores)+len(accepts) == 0 || r.Outcome == OutcomeRunning || r.Outcome == "" {
			continue
		}
		next := maps.Clone(known)
		for _, service := range slices.Sorted(maps.Keys(restores)) {
			state, safety, stopped := "", "", false
			for _, x := range SnapshotResults(r) {
				switch {
				case x.Service != service:
				case x.Operation == "restore":
					state = x.State
					stopped = x.Stopped
				case x.State == "saved":
					safety = x.ID
				}
			}
			before, was := known[service]
			// A restore that was never reached changed nothing, as when its
			// safety copy failed.
			if state == "not attempted" && r.Outcome != OutcomeUnknown {
				continue
			}
			u := Unknown{Service: service, SnapshotID: restores[service], RequestID: r.RequestID, SafetyID: safety, Base: r.Base,
				Restored: state == "restored", MayBeWriting: !stopped}
			if was && before.SafetyID != "" {
				u.SafetyID = before.SafetyID
			}
			next[service] = u
		}
		if r.HostUnknown != nil {
			answered := map[string]Unknown{}
			for _, h := range *r.HostUnknown {
				u, ok := next[h.Service]
				// Of a restore these records say nothing about.
				if !ok || h.RequestID != "" && h.RequestID != u.RequestID {
					u.MayBeWriting = true
				}
				u.Service, u.Restored, u.ServiceCreated = h.Service, h.Restored, h.ServiceCreated
				if h.SnapshotID != "" {
					u.SnapshotID, u.RequestID = h.SnapshotID, h.RequestID
				}
				answered[h.Service] = u
			}
			next = answered
		}
		known = next
	}
	var out []Unknown
	for _, service := range slices.Sorted(maps.Keys(known)) {
		out = append(out, known[service])
	}
	return out
}

// askUnknown asks the host whose data is unknown after a restore or an accept
// that did not succeed, by planning the same project without it, which changes
// nothing. Nil means it could not be asked.
func (s *Service) askUnknown(ctx context.Context, c agentapi.HostServiceClient, req *agentapi.DeployRequest) *[]Unknown {
	probe := proto.Clone(req).(*agentapi.DeployRequest)
	probe.Action = agentapi.DeployAction_DEPLOY_ACTION_UP
	probe.Restore, probe.AcceptData, probe.SkipSnapshots, probe.Images, probe.JobImages = nil, nil, nil, nil, nil
	probe.Pull, probe.Services, probe.RemoveSnapshots = agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED, nil, false
	ctx, cancel := context.WithTimeout(ctx, PlanAnswerTimeout)
	defer cancel()
	resp, err := c.Plan(ctx, &agentapi.PlanRequest{Request: probe})
	if err != nil {
		return nil
	}
	var items []*agentapi.UnknownData
	switch {
	case resp.GetPlan() != nil:
		items = resp.GetPlan().GetDataUnknown()
	case Reason(resp.GetRefusal().GetReason()) == ReasonDataUnknown:
		items = resp.GetRefusal().GetDataUnknown()
	default:
		return nil
	}
	out := unknownOf(items)
	return &out
}

// Snapshots lists what the host has recorded as saved of a stack's data, newest
// first. An error is never an empty list.
func (s *Service) Snapshots(ctx context.Context, stack store.StackID, host string) ([]*agentapi.DataSnapshot, error) {
	name, err := s.nameOf(stack)
	if err != nil {
		return nil, err
	}
	c, _, err := s.describe(ctx, host)
	if err != nil {
		return nil, err
	}
	return listSnapshots(ctx, c, name)
}

func listSnapshots(ctx context.Context, c agentapi.HostServiceClient, stack string) ([]*agentapi.DataSnapshot, error) {
	resp, err := c.ListDataSnapshots(ctx, &agentapi.ListDataSnapshotsRequest{Stack: stack})
	if err != nil {
		return nil, err
	}
	if resp.GetSnapshots() == nil {
		return nil, &Refused{Refusal: resp.GetRefusal()}
	}
	return resp.GetSnapshots().GetItems(), nil
}

// ImagePresence is which images a host has. A nil one was not read: it says
// neither that an image is there nor that it is gone.
type ImagePresence map[string][]string

// HostImages reads which images a host has.
func (s *Service) HostImages(ctx context.Context, host string) ImagePresence {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil
	}
	resp, err := c.ListImages(ctx, &agentapi.ListImagesRequest{})
	if err != nil {
		return nil
	}
	out := ImagePresence{}
	for _, x := range resp.GetImages() {
		// Dill's own tags hold an image and do not name it.
		names := slices.DeleteFunc(slices.Sorted(slices.Values(x.GetTags())), func(tag string) bool { return engine.KeptLabel([]string{tag}) != "" })
		out[strings.TrimPrefix(x.GetId(), "sha256:")] = names
	}
	return out
}

// Has reports that the image was read as there.
func (p ImagePresence) Has(id string) bool {
	_, ok := p[strings.TrimPrefix(id, "sha256:")]
	return ok
}

// Name is a name and tag the host has for the image, or "" when it has none or
// the images were not read.
func (p ImagePresence) Name(id string) string {
	if names := p[strings.TrimPrefix(id, "sha256:")]; len(names) > 0 {
		return names[0]
	}
	return ""
}

// Gone reports that the images were read and this one is not among them.
func (p ImagePresence) Gone(id string) bool { return p != nil && id != "" && !p.Has(id) }

// Restorable reports whether a snapshot can be put back.
func Restorable(x *agentapi.DataSnapshot) bool {
	return x.GetState() == "saved" || x.GetState() == "expired"
}

// SavedBy reports whether one of the stack's records sent the request that saved
// the snapshot. The host keeps snapshots by stack name, so it also lists those
// of a deleted stack of the same name; records are those since this one was made.
func SavedBy(records []*Record, host string, x *agentapi.DataSnapshot) bool {
	return slices.ContainsFunc(records, func(r *Record) bool {
		return r.Host == host && r.State != StateReviewed && r.RequestID == x.GetRequestId()
	})
}

// Where a snapshot that this stack did not save comes from, as far as Brine
// can tell.
const (
	OriginEarlierStack = "earlier stack" // a deleted stack of this name saved it
	OriginNoRecord     = "no record"
)

// Unrecorded is a snapshot a request restores that no record of this stack
// saved. Applying it takes its own confirmation.
type Unrecorded struct {
	Service string    `json:"service"`
	ID      string    `json:"id"`
	Origin  string    `json:"origin"`
	Created time.Time `json:"created,omitzero"`
	ImageID string    `json:"image_id,omitempty"`
}

// SnapshotOrigin says which stack saved a snapshot: "" for this one, by own,
// its records, and otherwise what all, every record under the name, shows.
func SnapshotOrigin(own, all []*Record, host string, x *agentapi.DataSnapshot) string {
	switch {
	case SavedBy(own, host, x):
		return ""
	case SavedBy(all, host, x):
		return OriginEarlierStack
	}
	return OriginNoRecord
}

// dataChoice is the request that does a restore or an accept.
type dataChoice struct {
	// start says it is a start, of a container that may have written: an up
	// would replace it.
	start bool
	// base is the earlier deploy that gives the files and images, or "" for the
	// current source where none is recorded, and images what each restored or
	// accepted service runs.
	base   string
	images map[string]string
	// unrecorded are the restored snapshots this stack did not save.
	unrecorded []Unrecorded
}

// prepareData turns a restore or an accept into the request that does it. The
// caller holds the stack's lock.
func (s *Service) prepareData(ctx context.Context, in *PlanInput) (out dataChoice, err error) {
	// Nothing of a deleted stack of this name is restored or run again.
	born, err := s.known(in.Stack)
	if err != nil {
		return out, err
	}
	records, err := s.Store.ListSince(in.Stack, born)
	if err != nil {
		return out, err
	}
	noted, err := s.Store.Noted(in.Stack)
	if err != nil {
		return out, err
	}
	unknown := noted.With(DataUnknown(records, in.Host), records, in.Host, born)
	entry := func(service string) (Unknown, bool) {
		i := slices.IndexFunc(unknown, func(u Unknown) bool { return u.Service == service })
		if i < 0 {
			return Unknown{}, false
		}
		return unknown[i], true
	}
	// The deploy that ran last and succeeded, unless a restore of one of these
	// services chose its own.
	base := in.GoBack
	for _, service := range slices.Concat(slices.Sorted(maps.Keys(in.Restore)), in.AcceptData) {
		if u, ok := entry(service); ok && base == "" {
			base = u.Base
		}
	}
	if base == "" {
		var newest *Record
		for _, r := range records {
			if r.Host == in.Host && r.Succeeded() && (newest == nil || r.CreatedAt.After(newest.CreatedAt)) {
				newest = r
			}
		}
		if newest != nil {
			base = newest.RequestID
		}
	}
	c, err := s.Dir.Client(in.Host)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, PlanAnswerTimeout)
	defer cancel()
	list, err := listSnapshots(ctx, c, in.name)
	if err != nil {
		return out, err
	}
	find := func(service, id string) *agentapi.DataSnapshot {
		for _, x := range list {
			if x.GetService() == service && x.GetId() == id {
				return x
			}
		}
		return nil
	}
	all, err := s.Store.List(in.Stack)
	if err != nil {
		return out, err
	}
	out.images = map[string]string{}
	for _, service := range slices.Sorted(maps.Keys(in.Restore)) {
		id := in.Restore[service]
		x := find(service, id)
		switch {
		case x == nil:
			for _, other := range list {
				if other.GetId() == id {
					return out, fmt.Errorf("%w: it is a snapshot of service %s, not %s", ErrSnapshotGone, other.GetService(), service)
				}
			}
			return out, ErrSnapshotGone
		case !Restorable(x):
			return out, fmt.Errorf("%w: its state is %s", ErrSnapshotGone, x.GetState())
		case x.GetImageId() == "":
			return out, fmt.Errorf("%w: the host did not record the image it was taken with", ErrSnapshotGone)
		}
		if origin := SnapshotOrigin(records, all, in.Host, x); origin != "" {
			if in.GoBack != "" {
				return out, ErrForeignSnapshot
			}
			u := Unrecorded{Service: service, ID: id, Origin: origin, ImageID: x.GetImageId()}
			if x.GetCreated() != nil {
				u.Created = x.GetCreated().AsTime()
			}
			out.unrecorded = append(out.unrecorded, u)
		}
		out.images[service] = x.GetImageId()
	}
	for _, service := range in.AcceptData {
		u, ok := entry(service)
		if !ok {
			return out, ErrNotUnknown
		}
		if u.ServiceCreated {
			if len(in.Restore) > 0 {
				return out, fmt.Errorf("%w: use the data of %s as it is first", ErrDataRequest, service)
			}
			return dataChoice{start: true}, nil
		}
		// The data is that of the image it was last run with.
		id := u.SafetyID
		if u.Restored {
			id = u.SnapshotID
		}
		if x := find(service, id); x.GetImageId() != "" {
			out.images[service] = x.GetImageId()
		}
	}
	out.base = base
	return out, nil
}

// DeletesData reports whether the record's request deletes the stack's volumes.
func (r *Record) DeletesData() bool { return r.peek().GetDeleteVolumes() }

// DeletedVolumes are the volumes such a review lists for removal, by name.
func (r *Record) DeletedVolumes() []string {
	plan, err := PlanOf(r)
	if err != nil || !r.DeletesData() {
		return nil
	}
	var names []string
	for _, c := range plan.GetChanges() {
		if c.GetResource().GetKind() == "volume" && c.GetVerb() == "remove" {
			names = append(names, c.GetResource().GetName())
		}
	}
	return names
}

// ConfirmedByName reports whether applying the record needs the stack's name
// typed: a teardown, a restore or accepted data.
func (r *Record) ConfirmedByName() bool {
	return r.ActionName() == ActionTeardown || len(r.Restores())+len(r.Accepts()) > 0
}

// DescribeRestores names what a record restores, for a log or a note.
func (r *Record) DescribeRestores() string {
	var out strings.Builder
	for _, service := range slices.Sorted(maps.Keys(r.Restores())) {
		out.WriteString(fmt.Sprintf(" %s from %.8s", service, r.Restores()[service]))
	}
	return out.String()
}
