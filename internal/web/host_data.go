package web

import (
	"context"
	"errors"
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
	// Command is the host command's name, empty for a container.
	Command       string
	WhileRunning  bool
	Shared, Stops string
	Safety        bool
	SnapshotID    string
	Created       time.Time
	ImageID       string
	CanSkip       bool
	Skipped       bool
}

// restoreOffer is a snapshot that matches the image a go back returns to.
type restoreOffer struct {
	Service, ID, ImageID string
	Created              time.Time
	Checked              bool
	// List is the restore list the choice leaves.
	List string
}

type hostDataReview struct {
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
	Unknown []string
	Offers  []restoreOffer
	// Unrecorded are restored snapshots this stack did not save, each
	// confirmed on its own.
	Unrecorded    []hostdeploy.Unrecorded
	Skipped       []string
	ConfirmByName bool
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

// dataReview fills what a review says about saved data.
func (h *Handler) dataReview(ctx context.Context, rec *hostdeploy.Record, plan *agentapi.DeployPlan) hostDataReview {
	d := hostDataReview{Wait: shortDuration(rec.SnapshotWait()), SkipList: strings.Join(rec.Skips(), ","),
		RestoreList: restoreList(rec.Restores()), Restoring: len(rec.Restores()) > 0, Accepting: rec.Accepts(),
		AcceptList: strings.Join(rec.Accepts(), ","), Skipped: rec.Skips(), ConfirmByName: rec.ConfirmedByName(), Unrecorded: rec.Unrecorded}
	for _, s := range plan.GetSnapshots() {
		step := hostStep{Service: s.GetService(), Action: s.GetAction(), Detail: s.GetDetail(), Command: s.GetHost(),
			WhileRunning: s.GetWhileRunning(), Shared: strings.Join(s.GetSharedWith(), ", "), Stops: strings.Join(s.GetStops(), ", "),
			Safety: s.GetKind() == "safety", SnapshotID: s.GetSnapshotId(), ImageID: s.GetImageId(),
			Skipped: slices.Contains(rec.Skips(), s.GetService())}
		if s.GetCreated() != nil {
			step.Created = s.GetCreated().AsTime()
		}
		// Skipping is offered for a save that would run.
		step.CanSkip = step.Action == "save"
		d.Steps = append(d.Steps, step)
	}
	for _, u := range plan.GetDataUnknown() {
		if rec.Restores()[u.GetService()] == "" && !slices.Contains(rec.Accepts(), u.GetService()) {
			d.Unknown = append(d.Unknown, u.GetService())
		}
	}
	if len(d.Accepting) > 0 {
		stopped := map[string]bool{}
		if records, err := h.hostDeploy.Store.List(rec.Stack); err == nil {
			for _, u := range hostdeploy.DataUnknown(records, rec.Host) {
				stopped[u.Service] = !u.MayBeWriting
			}
		}
		d.MayBeWriting = slices.ContainsFunc(d.Accepting, func(service string) bool { return !stopped[service] })
	}
	if rec.GoBack != "" {
		d.Offers = h.restoreOffers(ctx, rec)
	}
	return d
}

// restoreOffers are the snapshots that match the images a go back returns to,
// newest first, one for each service.
func (h *Handler) restoreOffers(ctx context.Context, rec *hostdeploy.Record) []restoreOffer {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	list, _, restores, err := h.hostDeploy.Snapshots(ctx, rec.Stack, rec.Host)
	if err != nil || !restores {
		return nil
	}
	records, err := h.ownRecords(rec.Stack)
	if err != nil {
		return nil
	}
	req := rec.Images()
	chosen := rec.Restores()
	var out []restoreOffer
	seen := map[string]bool{}
	for _, x := range list {
		service := x.GetService()
		if seen[service] || x.GetKind() == "safety" || !hostdeploy.Restorable(x) || !hostdeploy.SavedBy(records, rec.Host, x) || x.GetImageId() == "" || req[service] != x.GetImageId() {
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
	return out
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
	if slices.ContainsFunc(triggers, func(t webhooks.Trigger) bool { return t.Enabled && t.Action == "deploy" && t.StackID == id }) {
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
}

// unknownData lists a stack's services with unknown data, from its records. It
// asks no host.
func (h *Handler) unknownData(stack *store.Stack) []unknownView {
	host, deploys := h.deployHost(stack)
	if !deploys {
		return nil
	}
	records, err := h.ownRecords(stack.Name)
	if err != nil {
		return nil
	}
	blocking, _ := h.hostDeploy.Store.Unresolved(stack.Name)
	var out []unknownView
	for _, u := range hostdeploy.DataUnknown(records, host) {
		out = append(out, unknownView{Unknown: u, Stack: stack.Name, HostName: h.hostName(host), Blocked: blocking != nil,
			CanRestore: !u.ServiceCreated})
	}
	return out
}

type snapshotRow struct {
	Service, ID, ImageID, State, Kept string
	Created                           time.Time
	Safety, CanRestore                bool
	// Origin is empty for one this stack saved, and otherwise says whose it is
	// as far as Brine can tell: a hostdeploy origin, or "unreadable".
	Origin string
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
	for _, x := range list {
		row := snapshotRow{Service: x.GetService(), ID: x.GetId(), ImageID: x.GetImageId(), State: x.GetState(),
			Safety: x.GetKind() == "safety", Origin: "unreadable"}
		if readable {
			row.Origin = hostdeploy.SnapshotOrigin(records, all, host, x)
		}
		row.CanRestore = restores && readable && hostdeploy.Restorable(x)
		if x.GetCreated() != nil {
			row.Created = x.GetCreated().AsTime()
		}
		switch x.GetState() {
		case "saved":
			row.Kept = "no date reported"
		case "expired":
			row.Kept = "expired: past what the service keeps, still stored"
		}
		data.Rows = append(data.Rows, row)
	}
	h.renderPartial(w, r, "host-snapshots", data)
}

// usesSnapshots reports whether a plan of the stack on this host ever had a
// snapshot step.
func (h *Handler) usesSnapshots(stack, host string) bool {
	records, err := h.hostDeploy.Store.List(stack)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(records, func(rec *hostdeploy.Record) bool {
		if rec.Host != host {
			return false
		}
		plan, err := hostdeploy.PlanOf(rec)
		return err == nil && len(plan.GetSnapshots()) > 0
	})
}

// ---------------------------------------------------------------- records

// saveNotes say what a failed or unknown save left, and unknownSave that the
// command may still be running.
func saveNotes(rec *hostdeploy.Record) (notes []string, mayRun bool) {
	for _, f := range hostdeploy.SaveFailed(rec) {
		if f.State == "unknown" {
			mayRun = true
			if !rec.Acknowledged {
				notes = append(notes, "The save of "+f.Service+" may still be running, so "+f.Service+" stays stopped. Check on the host that the command is no longer running (a dill-snapshot- container, or the host command), then confirm below. Brine does not stop it for you.")
			}
			continue
		}
		note := "Saving " + f.Service + " failed, so the update stopped. "
		switch rec.AfterSave[f.Service] {
		case hostdeploy.ServiceRunning:
			note += f.Service + " was running again when Brine read the host."
		case hostdeploy.ServiceDown:
			note += f.Service + " was not running when Brine read the host. Check it."
		default:
			note += "Brine cannot tell whether " + f.Service + " is running again. Check the host."
		}
		notes = append(notes, note)
	}
	if rec.Outcome != hostdeploy.OutcomeUnknown {
		return notes, mayRun
	}
	// A request with no known outcome may have no restore step to report at all.
	ended := map[string]bool{}
	for _, x := range hostdeploy.SnapshotResults(rec) {
		if x.Operation == "restore" {
			ended[x.Service] = hostdeploy.Stopped(x.State)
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

// snapshotFields are the Activity fields of a record's saves and restores.
func snapshotFields(rec *hostdeploy.Record, add func(label, value string)) {
	for _, x := range hostdeploy.SnapshotResults(rec) {
		label := "Snapshot " + x.Service
		if x.Operation == "restore" {
			label = "Restore " + x.Service
		}
		add(label, x.State)
	}
	if accepted := rec.Accepts(); len(accepted) > 0 {
		add("Data used as it is", strings.Join(accepted, ", "))
	}
}
