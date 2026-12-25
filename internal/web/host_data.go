package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Saved data on the pages: what a review saves and restores, the list of a
// stack's snapshots, and the services a restore left with unknown data. Dill
// decides; the pages show its words and offer only what its agent reports.

// hostStep is one save or restore of a plan.
type hostStep struct {
	Service, Action, Detail string
	WhileRunning            bool
	Shared, Stops           string
	Safety                  bool
	SnapshotID              string
	Created                 time.Time
	ImageID                 string
	CanSkip                 bool
	Skipped                 bool
}

// restoreOffer is a snapshot that matches the image a go back returns to.
type restoreOffer struct {
	Service, ID, ImageID string
	Created              time.Time
	Checked              bool
	// List is the restore list the choice leaves.
	List string
}

// hostRemoval is what a plan deletes of one service's expired snapshots.
type hostRemoval struct {
	Service string
	// Snapshots are exactly those the request may delete. Waiting counts others
	// that could be deleted now, and Why says why some or all are left alone.
	Snapshots []removalRow
	Waiting   int
	Why       string
}

type removalRow struct {
	ID, ImageID   string
	Safety, Retry bool
	Created       time.Time
}

type hostDataReview struct {
	// Removals are the services with expired snapshots the recipe can delete.
	// Removing is that this request deletes some, RemoveAsked that it may, and
	// RemoveChoice carries that to the review's next plan: empty where the host
	// cannot, else on or off.
	Removals              []hostRemoval
	Removing, RemoveAsked bool
	RemoveChoice          string

	Steps []hostStep
	// Wait is the longest a save can take, and so a service can stay stopped.
	Wait string
	// SkipList and RestoreList carry the review's choices to its next plan.
	SkipList, RestoreList string
	AcceptList            string
	Restoring             bool
	Accepting             []string
	MayBeWriting          bool
	// Unknown are services whose data is unknown that this plan neither
	// restores nor accepts, so the host will refuse it.
	Unknown []unknownView
	Offers  []restoreOffer
	// OffersUnread says a go back could not read what is saved, so no offer
	// does not mean that nothing is.
	OffersUnread bool
	// Unrecorded are restored snapshots this stack did not save, each
	// confirmed on its own.
	Unrecorded    []hostdeploy.Unrecorded
	Skipped       []string
	ConfirmByName bool
	// Accepting is split into Fresh, whose save is skipped too because the old
	// data was deleted, and AsItIs. Unsaved is every other skipped service.
	Fresh, AsItIs, Unsaved []string
}

// restoreList is how a form names the snapshots to restore: service:id, joined
// by commas. Neither can hold a comma or a colon.
func restoreList(restores map[string]string) string {
	var out []string
	for service, id := range restores {
		out = append(out, service+":"+id)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func parseList(value string) []string {
	var out []string
	for _, v := range strings.Split(value, ",") {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// dataChoices reads a plan form's skip, restore and accept fields.
func dataChoices(r *http.Request, in *hostdeploy.PlanInput) error {
	in.SkipSnapshots = parseList(r.PostFormValue("skip"))
	in.AcceptData = parseList(r.PostFormValue("accept"))
	for _, item := range parseList(r.PostFormValue("restore")) {
		service, id, ok := strings.Cut(item, ":")
		if !ok || service == "" || id == "" || in.Restore[service] != "" {
			return errors.New("a restore names one snapshot for a service")
		}
		if in.Restore == nil {
			in.Restore = map[string]string{}
		}
		in.Restore[service] = id
	}
	return nil
}

// chooseRemoval applies the page's choice about expired snapshots: "" is on
// where the host and the action can, and anything but "on" is off.
func chooseRemoval(in *hostdeploy.PlanInput, choice string) {
	in.RemoveSnapshots, in.RemoveSnapshotsIfSupported = choice == "on", choice == ""
}

// chooseServiceRemoval applies the review's "Also remove", which is off unless
// ticked. It takes rollback with it: what is removed is not put back.
func chooseServiceRemoval(in *hostdeploy.PlanInput, choice string) {
	if choice == "on" {
		in.RemoveServices, in.Rollback, in.RollbackIfSupported = true, false, false
	}
}

// removalReview fills what a review says of expired snapshots.
func (d *hostDataReview) removalReview(rec *hostdeploy.Record, plan *agentapi.DeployPlan) {
	if d.RemoveAsked = rec.RemovesSnapshots(); d.RemoveAsked {
		d.RemoveChoice = "on"
	} else if rec.RemovalSupported {
		d.RemoveChoice = "off"
	}
	for _, r := range plan.GetRemovals() {
		one := hostRemoval{Service: r.GetService(), Waiting: int(r.GetWaiting()), Why: r.GetWhy()}
		for _, s := range r.GetSnapshots() {
			row := removalRow{ID: s.GetId(), ImageID: s.GetImageId(), Safety: s.GetKind() == "safety", Retry: s.GetRetry()}
			if s.GetCreated() != nil {
				row.Created = s.GetCreated().AsTime()
			}
			one.Snapshots = append(one.Snapshots, row)
		}
		// A service with nothing expired says nothing, so a review with no such
		// service has no choice to offer.
		if len(one.Snapshots) == 0 && one.Waiting == 0 && one.Why == "" {
			continue
		}
		d.Removing = d.Removing || len(one.Snapshots) > 0
		d.Removals = append(d.Removals, one)
	}
}

// dataReview fills what a review says about saved data.
func (h *Handler) dataReview(ctx context.Context, rec *hostdeploy.Record, plan *agentapi.DeployPlan) hostDataReview {
	d := hostDataReview{Wait: shortDuration(rec.SnapshotWait()), SkipList: strings.Join(rec.Skips(), ","),
		RestoreList: restoreList(rec.Restores()), Restoring: len(rec.Restores()) > 0, Accepting: rec.Accepts(),
		AcceptList: strings.Join(rec.Accepts(), ","), Skipped: rec.Skips(), ConfirmByName: rec.ConfirmedByName(), Unrecorded: rec.Unrecorded}
	ownerOnly := !mayOfContext(ctx).CanOwn()
	d.removalReview(rec, plan)
	for _, service := range d.Accepting {
		if slices.Contains(d.Skipped, service) {
			d.Fresh = append(d.Fresh, service)
		} else {
			d.AsItIs = append(d.AsItIs, service)
		}
	}
	for _, service := range d.Skipped {
		if !slices.Contains(d.Fresh, service) {
			d.Unsaved = append(d.Unsaved, service)
		}
	}
	for _, s := range plan.GetSnapshots() {
		step := hostStep{Service: s.GetService(), Action: s.GetAction(), Detail: s.GetDetail(),
			WhileRunning: s.GetWhileRunning(), Shared: strings.Join(s.GetSharedWith(), ", "), Stops: strings.Join(s.GetStops(), ", "),
			Safety: s.GetKind() == "safety", SnapshotID: s.GetSnapshotId(), ImageID: s.GetImageId(),
			Skipped: slices.Contains(rec.Skips(), s.GetService())}
		if s.GetCreated() != nil {
			step.Created = s.GetCreated().AsTime()
		}
		// Skipping is offered for a save that would run.
		step.CanSkip = step.Action == "save" && !ownerOnly
		d.Steps = append(d.Steps, step)
	}
	stopped := map[string]bool{}
	if stack, err := h.store.Get(rec.Stack); err == nil {
		views := h.unknownData(stack, rec.Restores(), rec.Accepts(), rec.Skips())
		for _, v := range views {
			stopped[v.Service] = !v.MayBeWriting
		}
		for _, u := range plan.GetDataUnknown() {
			if rec.Restores()[u.GetService()] != "" || slices.Contains(rec.Accepts(), u.GetService()) {
				continue
			}
			if i := slices.IndexFunc(views, func(v unknownView) bool { return v.Service == u.GetService() }); i >= 0 {
				views[i].ReadOnly = ownerOnly
				d.Unknown = append(d.Unknown, views[i])
			}
		}
	}
	if len(d.Accepting) > 0 {
		d.MayBeWriting = slices.ContainsFunc(d.Accepting, func(service string) bool { return !stopped[service] })
	}
	if rec.GoBack != "" {
		offers, err := h.restoreOffers(ctx, rec)
		if err != nil {
			log.Printf("host deploy: stack %q: the saved data a go back could restore was not read: %v", rec.Stack, err)
		}
		d.Offers, d.OffersUnread = offers, err != nil
		if ownerOnly {
			d.Offers, d.OffersUnread = nil, false
		}
	}
	return d
}

// restoreOffers are the snapshots that match the images a go back returns to,
// newest first, one for each service.
func (h *Handler) restoreOffers(ctx context.Context, rec *hostdeploy.Record) ([]restoreOffer, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, _, restores, err := h.hostDeploy.Snapshots(ctx, rec.Stack, rec.Host)
	if err != nil || !restores {
		return nil, err
	}
	records, err := h.ownRecords(rec.Stack)
	if err != nil {
		return nil, err
	}
	req := rec.Images()
	chosen := rec.Restores()
	images := h.hostDeploy.HostImages(ctx, rec.Host)
	var out []restoreOffer
	seen := map[string]bool{}
	for _, x := range list {
		service := x.GetService()
		if seen[service] || x.GetKind() == "safety" || !hostdeploy.Restorable(x) || !hostdeploy.SavedBy(records, rec.Host, x) || x.GetImageId() == "" || req[service] != x.GetImageId() ||
			images.Gone(x.GetImageId()) || (x.GetState() == "expired" && images == nil) {
			continue
		}
		seen[service] = true
		offer := restoreOffer{Service: service, ID: x.GetId(), ImageID: x.GetImageId(), Created: x.GetCreated().AsTime(), Checked: chosen[service] == x.GetId()}
		next := map[string]string{}
		for s, id := range chosen {
			next[s] = id
		}
		if offer.Checked {
			delete(next, service)
		} else {
			next[service] = x.GetId()
		}
		offer.List = restoreList(next)
		out = append(out, offer)
	}
	return out, nil
}

// redeployView is which earlier deploy a restore or an accept runs again, and
// how the stack's source and variables differ from it now.
type redeployView struct {
	At               time.Time
	Source, Revision string
	// Current is where the stack's files come from now, and Differs how they
	// compare with the deploy's: "differs", "same" or "unknown".
	Current, CurrentRevision, Differs string
	Changed                           []string
	ChangedKnown                      bool
}

func (h *Handler) redeploys(ctx context.Context, stack *store.Stack, rec *hostdeploy.Record) *redeployView {
	if rec.Base == "" {
		return nil
	}
	v := &redeployView{Source: sourceName(rec.Source), Revision: rec.Revision, Current: "workspace", Differs: "unknown"}
	if stack.Git != nil {
		v.Current = "Git"
	}
	if base, err := h.hostDeploy.Store.Load(rec.Stack, rec.Base); err == nil {
		v.At = base.CreatedAt
		v.Changed, v.ChangedKnown = h.hostDeploy.Store.ChangedVariables(base, rec)
		for i, name := range v.Changed {
			v.Changed[i] = strings.TrimPrefix(name, configvars.Prefix)
		}
	}
	src, err := h.hostSource(ctx, stack)
	if err != nil {
		return v
	}
	v.CurrentRevision = src.Revision
	switch digest, err := hostdeploy.ArchiveDigest(src); {
	case err != nil:
	case digest == rec.ArchiveDigest:
		v.Differs = "same"
	default:
		v.Differs = "differs"
	}
	return v
}

// deployTriggers says whether a trigger can deploy the stack's current source
// over what a go back or a restore runs: "yes", "" for none, or "unknown" when
// the triggers cannot be read.
func (h *Handler) deployTriggers(ctx context.Context, stack *store.Stack) string {
	if h.webhooks == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	triggers, err := h.webhooks.Triggers(ctx)
	if err != nil {
		return "unknown"
	}
	id := webhooks.StackID(stack.Name, stack.CreatedAt)
	if slices.ContainsFunc(triggers, func(t webhooks.Trigger) bool {
		return t.Enabled && (t.Action == "deploy" || t.Action == webhooks.ActionUpdate) && t.StackID == id
	}) {
		return "yes"
	}
	return ""
}

func sourceName(kind string) string {
	if kind == "git" {
		return "Git"
	}
	return "workspace"
}

func shortDuration(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// ---------------------------------------------------------------- stack page

// unknownView is a service whose data is unknown, with the ways on.
type unknownView struct {
	hostdeploy.Unknown
	Stack, HostName string
	// Blocked means an earlier request has to be resolved first.
	Blocked    bool
	CanRestore bool
	// What each way on asks to plan, beside what a review already chose. An
	// empty one is not offered.
	RetryVals, SafetyVals, AcceptVals string
	// FreshVals accepts the data and saves nothing first, for data that the
	// operator deleted.
	FreshVals string
	// Gone names the snapshots that cannot be restored because the host no
	// longer has their image.
	Gone []string
	// ReadOnly offers no way on: choosing one is the owner's.
	ReadOnly bool
}

// readOnly takes the ways on from an account that is not an owner.
func readOnly(views []unknownView, m may) []unknownView {
	for i := range views {
		views[i].ReadOnly = !m.CanOwn()
	}
	return views
}

// wayOn is the plan request that adds one service's choice to restores and
// accepts.
func wayOn(restores map[string]string, accepts, skips []string) string {
	vals := map[string]string{"action": "up"}
	if len(restores) > 0 {
		vals["restore"] = restoreList(restores)
	}
	if len(accepts) > 0 {
		vals["accept"] = strings.Join(accepts, ",")
	}
	if len(skips) > 0 {
		vals["skip"] = strings.Join(skips, ",")
	}
	out, _ := json.Marshal(vals)
	return string(out)
}

// unknownData lists a stack's services with unknown data, from its records and
// what its host last said. It asks no host. restores and accepts are what a
// review already chose, which each way on keeps.
func (h *Handler) unknownData(stack *store.Stack, restores map[string]string, accepts, skips []string) []unknownView {
	host, deploys := h.deployHost(stack)
	if !deploys {
		return nil
	}
	records, err := h.ownRecords(stack.Name)
	if err != nil {
		return nil
	}
	noted, err := h.hostDeploy.Store.Noted(stack.Name)
	if err != nil {
		return nil
	}
	blocking, _ := h.hostDeploy.Store.UnresolvedSince(stack.Name, stack.CreatedAt)
	var out []unknownView
	for _, u := range noted.With(hostdeploy.DataUnknown(records, host), records, host, stack.CreatedAt) {
		v := unknownView{Unknown: u, Stack: stack.Name, HostName: h.hostName(host), Blocked: blocking != nil,
			CanRestore: !u.ServiceCreated}
		restore := func(id string) string {
			if !v.CanRestore || id == "" {
				return ""
			}
			next := maps.Clone(restores)
			if next == nil {
				next = map[string]string{}
			}
			next[u.Service] = id
			return wayOn(next, accepts, skips)
		}
		v.RetryVals, v.SafetyVals = restore(u.SnapshotID), restore(u.SafetyID)
		accepted := append(slices.Clone(accepts), u.Service)
		v.AcceptVals = wayOn(restores, accepted, skips)
		// A container that may have written is only ever started as it is.
		if v.CanRestore {
			v.FreshVals = wayOn(restores, accepted, append(slices.Clone(skips), u.Service))
		}
		out = append(out, v)
	}
	if len(out) > 0 {
		h.withoutGone(stack.Name, host, out)
	}
	return out
}

// withoutGone takes away the restores of snapshots whose image the host no
// longer has. A host that cannot be asked leaves them offered: a plan of one is
// still refused.
func (h *Handler) withoutGone(stack, host string, views []unknownView) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	list, _, _, err := h.hostDeploy.Snapshots(ctx, stack, host)
	if err != nil || len(list) == 0 {
		return
	}
	images := h.hostDeploy.HostImages(ctx, host)
	gone := func(id string) bool {
		return slices.ContainsFunc(list, func(x *agentapi.DataSnapshot) bool {
			return x.GetId() == id && images.Gone(x.GetImageId())
		})
	}
	for i := range views {
		v := &views[i]
		if v.RetryVals != "" && gone(v.SnapshotID) {
			v.RetryVals, v.Gone = "", append(v.Gone, "the snapshot")
		}
		if v.SafetyVals != "" && gone(v.SafetyID) {
			v.SafetyVals, v.Gone = "", append(v.Gone, "the safety copy")
		}
	}
}

type snapshotRow struct {
	Service, ID, ImageID, State, Kept string
	Created                           time.Time
	Safety, CanRestore                bool
	// Gone says the host no longer has the image, so there is no restore.
	// Expired says it was past the keep rule, and Unchecked that the host's
	// images could not be read for one, which then is not offered either.
	Gone, Expired, Unchecked bool
	// Origin is empty for one this stack saved, and otherwise says whose it is
	// as far as Brine can tell: a hostdeploy origin, or "unreadable".
	Origin string
	// Removal says what became of its removal, once one was started.
	Removal string
}

// removalTexts say what a snapshot's state means once its removal was started.
// None of them can be restored.
var removalTexts = map[string]string{
	"removing":       "Its data is being deleted, so it can no longer be restored.",
	"removed":        "Its data was deleted by the remove command in the stack file. It cannot be restored.",
	"remove_failed":  "Deleting its data failed. It may be partly deleted, so it can no longer be restored. A later deploy that deletes expired snapshots tries again.",
	"remove_unknown": "Whether its data was deleted is unknown, and the remove command may still be running. It can no longer be restored. The next deploy that saves, restores or removes for this service first stops what is left of the command.",
}

type snapshotList struct {
	Stack, HostName string
	Rows            []snapshotRow
	// Unavailable says why the host could not be asked; it is not an empty list.
	Unavailable string
}

// hostSnapshots answers the saved-data list of the stack page. It answers
// nothing at all for a host that reports no snapshots, and for a stack that has
// none and never planned one.
func (h *Handler) hostSnapshots(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	host, deploys := h.deployHost(stack)
	if !deploys {
		return
	}
	data := snapshotList{Stack: stack.Name, HostName: h.hostName(host)}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list, supported, restores, err := h.hostDeploy.Snapshots(ctx, stack.Name, host)
	used := h.usesSnapshots(stack.Name, host)
	switch {
	case err != nil:
		if !used {
			return
		}
		n := h.hostMessage(err)
		data.Unavailable = n.Title + ". " + n.Text
	case !supported:
		if !used {
			return
		}
		data.Unavailable = hostdeploy.ErrSnapshotsUnsupported.Error()
	case len(list) == 0 && !used:
		return
	}
	// Unreadable records vouch for none, and a restore of this stack needs them.
	records, ownErr := h.ownRecords(stack.Name)
	all, allErr := h.hostDeploy.Store.List(stack.Name)
	readable := ownErr == nil && allErr == nil
	var images hostdeploy.ImagePresence
	if len(list) > 0 {
		images = h.hostDeploy.HostImages(ctx, host)
	}
	for _, x := range list {
		row := snapshotRow{Service: x.GetService(), ID: x.GetId(), ImageID: x.GetImageId(), State: x.GetState(),
			Safety: x.GetKind() == "safety", Origin: "unreadable", Removal: removalTexts[x.GetState()]}
		if readable {
			row.Origin = hostdeploy.SnapshotOrigin(records, all, host, x)
		}
		if hostdeploy.Restorable(x) {
			row.Gone = images.Gone(x.GetImageId())
			row.Expired = x.GetState() == "expired"
			// An expired snapshot's image is no longer kept for it, so it is
			// offered only when the image was read as there.
			row.Unchecked = row.Expired && images == nil
		}
		row.CanRestore = mayOf(r).CanOwn() && restores && readable && hostdeploy.Restorable(x) && !row.Gone && !row.Unchecked
		if x.GetCreated() != nil {
			row.Created = x.GetCreated().AsTime()
		}
		switch x.GetState() {
		case "saved":
			row.Kept = "by the keep rule in the recipe"
		case "expired":
			row.Kept = "still stored, past the keep rule in the recipe"
		}
		data.Rows = append(data.Rows, row)
	}
	h.renderPartial(w, r, "host-snapshots", data)
}

// usesSnapshots reports whether a plan of the stack on this host ever had a
// snapshot step.
func (h *Handler) usesSnapshots(stack, host string) bool {
	// Those that can be read are enough to say it did.
	records, _ := h.hostDeploy.Store.List(stack)
	return slices.ContainsFunc(records, func(rec *hostdeploy.Record) bool {
		if rec.Host != host {
			return false
		}
		plan, err := hostdeploy.PlanOf(rec)
		return err == nil && len(plan.GetSnapshots()) > 0
	})
}

// ---------------------------------------------------------------- records

// saveNotes say what a failed or unknown save left, and mayRun that a save or
// restore command may still be running: it may unless Dill says it stopped.
func saveNotes(rec *hostdeploy.Record) (notes []string, mayRun bool) {
	unknown := rec.Outcome == hostdeploy.OutcomeUnknown
	for _, f := range hostdeploy.SaveFailed(rec) {
		if !f.Stopped {
			mayRun = true
			if unknown && rec.Acknowledged {
				continue
			}
			note := "The save of " + f.Service + " may still be running"
			if f.State == "unknown" {
				note += ", so " + f.Service + " stays stopped"
			}
			note += ". Check on the host that its dill-snapshot- container is no longer running"
			if unknown {
				note += ", then confirm below"
			}
			notes = append(notes, note+". Brine does not stop it for you.")
			continue
		}
		note := "Saving " + f.Service + " failed, so the update stopped. Its command is no longer running. "
		switch rec.AfterSave[f.Service] {
		case hostdeploy.ServiceRunning:
			note += f.Service + " is running again."
		case hostdeploy.ServiceDown:
			note += f.Service + " was not running when Brine read the host. Check it."
		default:
			note += "Brine cannot tell whether " + f.Service + " is running again. Check the host."
		}
		note += " If there is nothing worth saving, as after its volume was deleted, plan again and choose "
		if rec.Restores()[f.Service] != "" {
			note += "“Restore " + f.Service + " without a safety copy” on the review."
		} else {
			note += "“Update " + f.Service + " without saving it” on the review."
		}
		notes = append(notes, note)
	}
	if !unknown {
		return notes, mayRun
	}
	// A request with no known outcome may have no restore step to report at all.
	ended := map[string]bool{}
	for _, x := range hostdeploy.SnapshotResults(rec) {
		if x.Operation == "restore" {
			ended[x.Service] = x.Stopped
		}
	}
	for _, service := range slices.Sorted(maps.Keys(rec.Restores())) {
		if ended[service] {
			continue
		}
		mayRun = true
		if !rec.Acknowledged {
			notes = append(notes, "The restore of "+service+" may still be writing. Check on the host that the command is no longer running, then confirm below. This does not accept the data.")
		}
	}
	return notes, mayRun
}

// RemovalNotes say which expired snapshots a request did not delete, or cannot
// say it did. The request itself is not failed by them. An acknowledgement does
// not settle an unknown one, so none is offered for it.
func RemovalNotes(rec *hostdeploy.Record) []string {
	var notes []string
	for _, x := range hostdeploy.SnapshotResults(rec) {
		if x.Operation != "remove" {
			continue
		}
		switch x.State {
		case "remove_failed":
			notes = append(notes, "Deleting the expired snapshot "+x.ID+" of "+x.Service+" failed. It may be partly deleted, so it can no longer be restored. A later deploy that deletes expired snapshots tries again.")
		case "remove_unknown":
			notes = append(notes, "Whether the expired snapshot "+x.ID+" of "+x.Service+" was deleted is unknown, and its remove command may still be running. It can no longer be restored. The next deploy that saves, restores or removes for "+x.Service+" first stops what is left of the command, and goes no further if it cannot.")
		}
	}
	return notes
}

// HeldByRemovalNote is what to do about a decline that hostdeploy.HeldByRemoval
// names. The host's own words are shown with it and say which command is left.
const HeldByRemovalNote = "Nothing was changed: the remove command of an earlier deploy may still be running, and data is not saved or restored beside it. See on the host that its dill-snapshot- container has ended, then try again; the host asks again each time. Updating the service without saving it is not held back."

// RestoredNote says what a restore that worked leaves behind, whether or not
// its service came up: whose the data is now, and which image the next deploy
// runs on it. It is empty when nothing was restored.
func RestoredNote(rec *hostdeploy.Record) string {
	var restored []string
	for _, x := range hostdeploy.SnapshotResults(rec) {
		if x.Operation == "restore" && x.State == "restored" {
			restored = append(restored, x.Service)
		}
	}
	if len(restored) == 0 {
		return ""
	}
	names := strings.Join(restored, ", ")
	note := "The data of " + names + " is restored: it is the snapshot's."
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
	case hostdeploy.OutcomeUnknown:
		note += " Whether " + names + " is running is unknown."
	default:
		note += " The request did not succeed after that, so " + names + " may be down or unhealthy."
	}
	return note + " The next plain deploy or update runs the image in the current stack file on this data, saving it first where the service has a snapshot block. To stay on the older image, use “Go back” instead."
}

// snapshotFields are the Activity fields of a record's saves, restores and
// removals.
func snapshotFields(rec *hostdeploy.Record, add func(label, value string)) {
	for _, x := range hostdeploy.SnapshotResults(rec) {
		label, value := "Snapshot "+x.Service, x.State
		switch x.Operation {
		case "restore":
			label = "Restore " + x.Service
		case "expire":
			label = "Old snapshot of " + x.Service
			value = fmt.Sprintf("%.8s expired; its data is still stored", x.ID)
		case "remove":
			label, value = "Remove snapshot of "+x.Service, x.ID+" "+x.State
		}
		add(label, value)
	}
	if accepted := rec.Accepts(); len(accepted) > 0 {
		label := "Data used as it is"
		if rec.DataAction() == "Start fresh" {
			label = "Started fresh"
		}
		add(label, strings.Join(accepted, ", "))
	}
}

// ErrMayBeWriting refuses, over the API, accepting data while a restore command
// may still be writing it, unless the caller says that it knows.
var ErrMayBeWriting = errors.New("the restore command may still be writing; check the host, then send may_be_writing")

// AutomateHostAccept plans and applies running services on data a restore left
// unknown, for the API's call, which carries the stack's name. Nothing else
// calls it.
func (h *Handler) AutomateHostAccept(ctx context.Context, name, actor string, services []string, confirm string, mayBeWriting, fresh bool) (hostdeploy.AutomateResult, error) {
	in, err := h.automateInput(ctx, name, actor, hostdeploy.ActionUp, confirm, nil)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.AcceptData = services
	if fresh {
		in.SkipSnapshots = services
	}
	stack, err := h.store.Get(name)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	known := h.unknownData(stack, nil, nil, nil)
	// Of a stack made again, Brine knows nothing until the host says it.
	if slices.ContainsFunc(services, func(s string) bool {
		return !slices.ContainsFunc(known, func(u unknownView) bool { return u.Service == s })
	}) {
		if err := h.hostDeploy.AskUnknown(ctx, in); err != nil {
			return hostdeploy.AutomateResult{}, err
		}
		known = h.unknownData(stack, nil, nil, nil)
	}
	for _, v := range known {
		if v.MayBeWriting && !mayBeWriting && slices.Contains(services, v.Service) {
			return hostdeploy.AutomateResult{}, ErrMayBeWriting
		}
		if fresh && !v.CanRestore && slices.Contains(services, v.Service) {
			return hostdeploy.AutomateResult{}, fmt.Errorf("%w: %s has a container that may have written, so it cannot start fresh", hostdeploy.ErrDataRequest, v.Service)
		}
	}
	return h.hostDeploy.Automate(ctx, in, nil)
}

// DataUnknownNote says, for the API, whose data is unknown and what names the
// ways on.
func (h *Handler) DataUnknownNote(name string) string {
	stack, err := h.store.Get(name)
	if err != nil {
		return ""
	}
	var out []string
	for _, v := range h.unknownData(stack, nil, nil, nil) {
		words := "The data of " + v.Service + " is unknown."
		if v.SnapshotID != "" && v.CanRestore {
			words += " Restore snapshot " + v.SnapshotID
			if v.SafetyID != "" {
				words += " or the safety copy " + v.SafetyID
			}
			words += " with restore-data, or use it"
		} else {
			words += " Use it"
		}
		words += " as it is with accept-data."
		if v.CanRestore {
			words += " If the old data was deleted, start_fresh with accept-data starts it on what the volume holds now, with nothing saved first."
		}
		if v.MayBeWriting {
			words += " The restore command may still be writing."
		}
		out = append(out, words)
	}
	return strings.Join(out, " ")
}
