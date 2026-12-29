package web

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Needs attention is what internal/findings judges to be wrong, as a page shows
// it: its link and button, its order, and what a role may see. The items about
// drafts, people and the switches are made here, as they are about who is
// signed in and what the pages offer.

// Attention severities, as findings has them.
const (
	attentionErr     = string(findings.Err)
	attentionUnknown = string(findings.Unknown)
	attentionWarn    = string(findings.Warn)
)

// kindUnavailable is the item for an inventory that could not be read.
const kindUnavailable = "Inventory unavailable"

// attentionItem is one row of the "needs attention" queue. Reason is text the
// system reported (engine status, sync error, delivery error), not Brine's guess.
type attentionItem struct {
	Sev, Title, Kind, Reason, Meta string
	Href, Action                   string
	// Since is the engine's own "12 minutes ago" for a container that ended.
	Since   string
	At      time.Time // zero when no event time was reported
	AtLabel string    // prefix for At, e.g. "last sync"
	// Other is set for a container that belongs to none of Brine's stacks. It is
	// listed apart and not counted.
	Other bool
}

// On is Meta, or nothing where the title already ends with it: a stack that is
// named with its host does not name it twice.
func (i attentionItem) On() string {
	if strings.HasSuffix(i.Title, " "+i.Meta) {
		return ""
	}
	return i.Meta
}

// peopleHref is where the items about people lead. None of them is a failure.
const peopleHref = "/settings/people"

// Level is the item's alert level: something wrong, not known, or only waiting.
func (i attentionItem) Level() string {
	switch {
	case i.Href == peopleHref:
		return "waiting"
	case i.Sev == attentionErr:
		return "wrong"
	case i.Sev == attentionUnknown:
		return "unknown"
	}
	switch i.Kind {
	case "Waiting for approval", "Approval expired", "Draft to review", "Drafts to review", "Webhook retrying", "Backup overdue", "Trigger expired":
		return "waiting"
	}
	return "wrong"
}

// rank orders the queue: wrong, not known, waiting; a failure before a warning.
func (i attentionItem) rank() int {
	switch i.Level() {
	case "wrong":
		if i.Sev == attentionErr {
			return 0
		}
		return 1
	case "unknown":
		return 2
	}
	return 3
}

// Actions is the one thing the item's alert offers.
func (i attentionItem) Actions() []alertAction {
	if i.Href == "" {
		return nil
	}
	return []alertAction{{Label: i.Action, Href: i.Href, Aria: i.Action + ": " + i.Title + " " + i.Kind, Plan: i.Action == "Plan"}}
}

// highestLevel is the level the header's count shows.
func highestLevel(items []attentionItem) string {
	level := "waiting"
	for _, item := range items {
		switch item.Level() {
		case "wrong":
			return "wrong"
		case "unknown":
			level = "unknown"
		}
	}
	return level
}

// attentionInput is everything the queue is built from: the facts that are
// judged, and what only the page knows.
type attentionInput struct {
	findings.Facts
	Now time.Time
	// Labels are what an item calls a stack that is named with its host.
	Labels map[string]string

	// Drafts are the items of what agents proposed, for the owner only.
	Drafts []attentionItem
	// SwitchesDamaged says the saved switches cannot be used; for the owner only.
	SwitchesDamaged bool
	// PeopleLow says the list of people who signed in can take only PeopleFree
	// more without a role; for the owner only.
	PeopleLow  bool
	PeopleFree int
	// Newcomers are those who signed in and wait for a role; for the owner
	// only. It is no alert.
	Newcomers []string
}

func stackHref(at string) string { return "/stacks/" + at }

// stackOf is the "host/name" of the stack a link leads into, or "".
func stackOf(href string) string {
	rest, ok := strings.CutPrefix(href, "/stacks/")
	if !ok {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "?")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// title is what an item calls the stack at "host/name".
func (in attentionInput) title(at string) string {
	_, name, _ := strings.Cut(at, "/")
	return cmp.Or(in.Labels[at], name)
}

// buildAttention turns what was read into the severity-ordered queue.
func buildAttention(in attentionInput) []attentionItem {
	items := in.ownItems()
	for _, f := range findings.Judge(in.Facts, in.Now).Findings {
		items = append(items, in.item(f))
	}

	// Most severe first, then newest. Items without a reported time follow the dated
	// ones of the same severity; ties keep a stable order.
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if ra, rb := a.rank(), b.rank(); ra != rb {
			return ra < rb
		}
		if a.At.IsZero() != b.At.IsZero() {
			return !a.At.IsZero()
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Title < b.Title
	})
	return items
}

// ownItems are the items that are not findings.
func (in attentionInput) ownItems() []attentionItem {
	var items []attentionItem
	add := func(item attentionItem) { items = append(items, item) }
	if in.PeopleLow {
		add(attentionItem{Sev: attentionWarn, Title: "People", Kind: "Waiting list nearly full", Reason: fmt.Sprintf("Room for %d more. After that, a new person replaces the one who waited longest.", in.PeopleFree), Href: peopleHref, Action: "Open", At: in.Now})
	}
	if n := len(in.Newcomers); n > 0 {
		// The title is never a person's name: the dashboard takes a title to be a stack's or a host's.
		kind := in.Newcomers[0] + " waits for a role"
		if n > 1 {
			kind = fmt.Sprintf("%d people wait for a role", n)
		}
		add(attentionItem{Sev: attentionWarn, Title: "People", Kind: kind, Href: peopleHref, Action: "Open", At: in.Now})
	}

	if in.SwitchesDamaged {
		add(attentionItem{Sev: attentionUnknown, Title: "Settings", Kind: "Switches unreadable", Reason: "switches.json cannot be used, so webhooks, the console and the Prometheus page are off and no backup is removed.", Href: "/settings/general", Action: "Open", At: in.Now})
	}
	return append(items, in.Drafts...)
}

// item is a finding as the page shows it.
func (in attentionInput) item(f findings.Finding) attentionItem {
	item := attentionItem{Sev: string(f.Severity), Title: f.Subject.Name, Kind: f.Word, Reason: f.Reason, Since: f.Ended,
		At: f.Since, AtLabel: atLabels[f.SinceIs], Meta: metaOf(f), Other: f.Other}
	if f.Subject.Stack != "" {
		item.Title = in.title(f.Subject.Stack)
	}
	item.Href, item.Action = linkOf(f)
	return item
}

// atLabels are the words before a finding's time. A time that needs none is not
// listed.
var atLabels = map[findings.When]string{
	findings.LastSync: "last sync", findings.LastSeen: "last seen", findings.LastAnswered: "last answered", findings.LastSuccess: "last success",
	findings.Tried: "tried", findings.ReadAt: "read", findings.Planned: "planned", findings.Ended: "ended",
	findings.RestoreBegan: "restore", findings.DeployBegan: "deploy",
}

// ofContainers are the kinds that are of one container, or of a stack by its
// containers.
var ofContainers = map[findings.Kind]bool{
	findings.ContainerCrashed: true, findings.ContainerKilled: true, findings.ContainerRestarting: true, findings.ContainerUnhealthy: true,
	findings.ContainerWaiting: true, findings.ContainerNoNetwork: true, findings.ContainerStateUnknown: true,
	findings.JobFailed: true, findings.JobUnknown: true, findings.JobWarning: true,
}

// oneContainer reports whether a finding of containers is of one that is named
// as itself, and not of a stack as a whole.
func oneContainer(f findings.Finding) bool {
	return ofContainers[f.Kind] && (f.Subject.Job != "" || f.Subject.Stack == "")
}

// metaOf is what an item says beside its name.
func metaOf(f findings.Finding) string {
	about := f.Subject
	switch {
	case ofContainers[f.Kind]:
		var parts []string
		if about.Job != "" {
			parts = append(parts, "Job "+about.Job)
		} else if about.Project != "" {
			parts = append(parts, "in "+about.Project)
		}
		if about.HostName != "" {
			parts = append(parts, "on "+about.HostName)
		}
		return strings.Join(parts, " ")
	case strings.HasPrefix(string(f.Kind), "stack_backup") && about.Stack != "":
		if about.Job == "" {
			return "Stack data"
		}
		return "Job " + about.Job
	}
	switch f.Kind {
	case findings.DataUnknown, findings.SnapshotNotDeleted, findings.SnapshotRemovalUnknown:
		return about.HostName
	case findings.ContainersSetAside:
		if about.Host != hostdeploy.LocalHost && about.HostName != "" {
			return fmt.Sprintf("%s · %d set aside", about.HostName, f.Count)
		}
		return fmt.Sprintf("%d set aside", f.Count)
	case findings.DeliveryFailed:
		return fmt.Sprintf("%d attempts", f.Count)
	case findings.DeliveryRetrying:
		return fmt.Sprintf("attempt %d", f.Count)
	case findings.BackupOverdue:
		return scheduleLabel(f.Every)
	}
	return ""
}

// linkOf is where an item leads and what its button says, before the role of
// who is asking takes from it.
func linkOf(f findings.Finding) (href, action string) {
	about := f.Subject
	stack := stackHref(about.Stack)
	host := hostsPath + "/" + about.Host
	switch {
	case oneContainer(f) && about.Host == hostdeploy.LocalHost:
		return "/containers/" + url.PathEscape(about.Container), "Open"
	case oneContainer(f):
		return host + "/containers/" + about.Container, "Open"
	case ofContainers[f.Kind]:
		return stack, "Open"
	}
	switch f.Kind {
	case findings.InventoryUnavailable, findings.DeployRecordsUnavailable, findings.StackBackupsUnavailable:
		return "/stacks", "Open"
	case findings.StackUnreadable, findings.GitSyncFailed, findings.DataUnknown:
		return stack, "Open"
	case findings.DeployFailed, findings.DeployCancelled, findings.DeployUnknown, findings.SnapshotNotDeleted, findings.SnapshotRemovalUnknown:
		return stack + "?tab=history", "Open"
	case findings.StackBackupFailed, findings.StackBackupSkipped, findings.StackBackupUnknown, findings.StackBackupOverdue,
		findings.StackBackupMissing, findings.StackBackupOff, findings.StackBackupMoved:
		return stack + "?tab=backups", "Open"
	case findings.ContainersSetAside:
		return stack, "Recover"
	case findings.ChangedOutside, findings.AutoDeployFailed, findings.AutoDeployRefused, findings.AutoDeployUnknown:
		return stack, "Plan"
	case findings.MoveRunning, findings.MoveWaiting, findings.MoveUnknown:
		return stack + "/move", "Open move"
	case findings.ApprovalWaiting, findings.ApprovalExpired:
		return stack + "?review=waiting", "Review"
	case findings.ContainersNotRead:
		return "/containers?host=" + about.Host, "Open"
	case findings.ContainersNotObserved:
		if about.Host == hostdeploy.LocalHost {
			return "/containers", "Open"
		}
		return "/containers?host=" + about.Host, "Open"
	case findings.EngineUnavailable:
		// Brine's own machine is judged by the read of its containers, so that is
		// where it leads.
		if about.Host == hostdeploy.LocalHost {
			return "/containers?host=" + about.Host, "Open"
		}
		return host, "Open"
	case findings.HostRefused, findings.HostUpgradeFailed, findings.HostUpgrading, findings.HostNotConnected, findings.HostNotUsed, findings.DiskFull:
		return host, "Open"
	case findings.BackupFailed, findings.BackupOverdue, findings.BackupHistoryUnavailable:
		return "/settings/backup", "Open"
	case findings.TriggerExpired, findings.TriggersUnavailable, findings.TriggerStorageFailing:
		return "/settings/webhooks#incoming", "Open"
	case findings.DeliveryStorageFailing, findings.DeliveryFailed, findings.DeliveryRetrying, findings.DeliveriesUnavailable:
		return "/settings/webhooks", "Open"
	case findings.AlertLost, findings.AlertDestinationUnreadable, findings.AlertsNotDelivered, findings.AlertsUnavailable:
		return "/settings/alerts", "Open"
	case findings.AuditWriteFailed, findings.AuditUnavailable:
		return "/settings/audit", "Open"
	}
	return "", ""
}

// attentionSnapshot is one read of every source the dashboard and the header pill use.
type attentionSnapshot struct {
	Stacks     []*store.Stack
	Containers []engine.ContainerInfo
	Input      attentionInput
	Items      []attentionItem
	// Others are the containers with a problem that are in no stack of Brine's.
	Others []attentionItem
	// NotRead names the paired hosts whose containers Brine has no current
	// read of; Reread is whether a page someone opens should read them.
	NotRead []string
	Reread  bool
}

// readAttention reads the sources and builds the queue. Recorded outcomes need an
// interactive browser session, as on their own pages; without one they are not read
// and not reported.
//
// reading names paired hosts that have not answered this request: nothing is
// said of their containers.
func (h *homePages) readAttention(r *http.Request, reading ...string) attentionSnapshot {
	return h.attentionOf(r, h.inventory(), reading...)
}

// inventory is one reading of the stacks, for a request that uses it in more
// than one place.
type inventory struct {
	stacks     []*store.Stack
	unreadable []store.UnreadableStack
	err        error
}

func (h *Handler) inventory() inventory {
	stacks, unreadable, err := h.Stacks.ListAll()
	return inventory{stacks, unreadable, err}
}

// attentionOf is readAttention with the stacks already read.
func (h *homePages) attentionOf(r *http.Request, inv inventory, reading ...string) attentionSnapshot {
	snap := attentionSnapshot{}
	in := attentionInput{Now: time.Now().UTC()}
	in.PendingAfter = h.Deploys.PendingAfter()
	in.Names, in.Labels = namer(h.hostNamer()), map[string]string{}
	for _, st := range inv.stacks {
		in.Labels[h.at(st)] = h.label(st)
	}
	in.Drafts = h.accounts.draftAttention(r, in.Now)
	snap.Stacks, in.Unreadable = inv.stacks, inv.unreadable
	in.StacksRead = readOf(inv.err)
	var unreadPlans bool
	in.Waiting, unreadPlans = h.deploys.waitingPlans(snap.Stacks, in.Now)
	for _, st := range snap.Stacks {
		if m, err := h.moves.moveOf(st); err != nil || m != nil {
			in.Moves = append(in.Moves, findings.Move{Stack: h.at(st), View: m, Err: err})
		}
	}
	var err error
	var local fleet.Reading
	live := liveOf(r.Context())
	if live != nil {
		// One that has not answered yet is not one that failed.
		local, err = live.local, live.containersErr
	} else {
		local, err = h.engines.ReadContainers(r.Context(), hostdeploy.LocalHost)
	}
	switch {
	case live != nil && live.reading:
		in.ContainersRead = findings.Unread
	case err != nil:
		in.ContainersRead, in.Local, in.Machine = findings.Failed, local, h.machineName(r.Context())
	default:
		in.ContainersRead = findings.Done
	}
	// Only what this read gave is judged, never what an earlier one found.
	if err == nil {
		snap.Containers = slices.Clone(local.Containers)
	}
	// A restart count costs one inspect per container, so read it only for the
	// containers that are restarting right now (the cache cap bounds the rest).
	var looping []int
	for i, c := range snap.Containers {
		if classifyContainer(c).Class == "restarting" {
			looping = append(looping, i)
		}
	}
	if len(looping) > 0 {
		subset := make([]engine.ContainerInfo, len(looping))
		for j, i := range looping {
			subset[j] = snap.Containers[i]
		}
		engine.AttachRestartCounts(r.Context(), h.Agent.Engine(), subset)
		for j, i := range looping {
			snap.Containers[i].RestartCount = subset[j].RestartCount
		}
	}
	if in.StacksRead == findings.Failed {
		snap.Stacks = nil
	} else {
		// These are read stack by stack, so without the stacks none of them is.
		in.AutoDeploysRead, in.WaitingRead, in.MovesRead = findings.Done, findings.Done, findings.Done
		if unreadPlans {
			in.WaitingRead = findings.Failed
		}
	}
	in.Stacks, in.Containers = snap.Stacks, snap.Containers
	in.AutoDeploys = map[string]deploys.AutoDeployStatus{}
	for _, s := range in.Stacks {
		if st := h.stacks.autoStatusOf(s); st != nil {
			in.AutoDeploys[h.at(s)] = st.AutoDeployStatus
		}
	}
	if h.fleetOn(r) {
		in.HostsRead, in.Hosts = findings.Done, h.fleet.dir.List()
		names := h.hostNames(r.Context())
		for i := range in.Hosts {
			in.Hosts[i].Name = names[in.Hosts[i].ID]
		}
		if len(in.Hosts) > 0 {
			in.LocalName = names[hostdeploy.LocalHost]
		}
		in.HostContainers = map[string]fleet.Reading{}
		for _, host := range in.Hosts {
			if !slices.Contains(reading, host.ID) {
				in.HostContainers[host.ID] = h.fleet.engines.Containers(host.ID)
			}
		}
	}

	if h.liveAllowed(r) {
		in.Machine, in.Disks = h.machineName(r.Context()), map[string]*findings.Disk{}
		for _, id := range append([]string{hostdeploy.LocalHost}, slices.Collect(maps.Keys(in.HostContainers))...) {
			in.Disks[id] = h.hosts.diskRead(r.Context(), id)
		}
	}

	in.Containers = h.Deploys.MarkedOn(hostdeploy.LocalHost, in.Stacks, in.Containers)
	for id, on := range in.HostContainers {
		on.Containers = h.Deploys.MarkedOn(id, in.Stacks, on.Containers)
		in.HostContainers[id] = on
	}

	if auth.CookieAuthenticated(r) {
		if _, release, ok := h.Auth.SessionContext(r); ok {
			defer release()
			if in.StacksRead == findings.Done {
				var unreadRecords, unreadNotes bool
				in.Deploys, unreadRecords = h.readDeploys(snap.Stacks)
				in.Changed = h.stacks.changedStacks(snap.Stacks)
				in.Noted, unreadNotes = h.readNoted(snap.Stacks)
				in.DeploysRead = findings.Done
				if unreadRecords || unreadNotes {
					in.DeploysRead = findings.Failed
				}
			}
			if h.hooks() != nil && auth.IsAccount(r) {
				in.Triggers, err = h.hooks().Triggers(r.Context())
				in.TriggersRead = readOf(err)
				switch {
				case in.StacksRead == findings.Failed:
					// Without the stacks there are no schedules to judge.
				case err != nil:
					in.StackBackupsRead = findings.Failed
				default:
					var unreadRuns bool
					in.StackBackups, unreadRuns = h.backups.readStackBackups(r.Context(), snap.Stacks, in.Triggers)
					in.StackBackupsRead = findings.Done
					if unreadRuns {
						in.StackBackupsRead = findings.Failed
					}
				}
				in.Automation = h.hooks().Health()
				in.Destinations, err = h.hooks().AlertDestinations(r.Context())
				in.AlertsRead = readOf(err)
				in.AlertsLost = h.hooks().AlertsLost()
				in.Observing = true
			}
		}
	}
	in.SwitchesDamaged = auth.IsOwner(r) && h.Switches.Damaged() != nil
	if h.backup() != nil {
		in.BackupInterval = h.backup().Settings().Interval
		in.Backups, err = h.backup().History()
		in.BackupsRead = readOf(err)
	}
	if auth.IsOwner(r) {
		in.PeopleFree, in.PeopleLow = h.Auth.ListRoom()
		in.Newcomers = h.newcomers()
	}
	if auth.IsAccount(r) {
		st := h.Audit.Status()
		in.Audit = &st
	}
	if h.hooks() != nil {
		endpoints, err := h.hooks().Endpoints(r.Context())
		var deliveries []webhooks.Delivery
		if err == nil {
			deliveries, err = h.hooks().Deliveries(r.Context(), "")
		}
		if in.DeliveriesRead = readOf(err); err == nil {
			names := map[string]string{}
			for _, ep := range endpoints {
				names[ep.ID] = ep.Name
			}
			for _, d := range deliveries {
				name, ok := names[d.EndpointID]
				if !ok {
					continue
				}
				in.Deliveries = append(in.Deliveries, findings.Delivery{Endpoint: name, Status: string(d.Status), Attempts: d.Attempts, HTTPStatus: d.HTTPStatus, ErrorCategory: d.ErrorCategory, At: d.UpdatedAt})
			}
		}
	}

	snap.Input = in
	snap.Items = buildAttention(in)
	if !mayOf(r).CanOwn() {
		// The item stays; the page it would open is the owner's.
		for i := range snap.Items {
			if ownerPage(snap.Items[i].Href) {
				snap.Items[i].Href, snap.Items[i].Action = "", ""
			}
		}
	}
	if !mayOf(r).CanRun() {
		// A viewer reaches the stack but no review.
		for i := range snap.Items {
			if snap.Items[i].Action == "Review" || snap.Items[i].Action == "Plan" {
				snap.Items[i].Action = "Open"
			}
		}
	}
	for _, item := range snap.Items {
		if item.Other {
			snap.Others = append(snap.Others, item)
		}
	}
	snap.Items = slices.DeleteFunc(snap.Items, func(i attentionItem) bool { return i.Other })
	snap.NotRead, snap.Reread = hostsNotRead(in, in.Now)
	return snap
}

// readOf is what became of a read that gave err.
func readOf(err error) findings.Read {
	if err != nil {
		return findings.Failed
	}
	return findings.Done
}

// newcomers are those who wait for an owner to give them a role. Where the
// provider's groups give the roles, nobody does.
func (h *Handler) newcomers() (out []string) {
	if !h.Auth.OIDCEnabled() || h.Auth.ProviderGroups() {
		return nil
	}
	// Unread, none is named; the People page says it cannot be read.
	people, _ := h.Auth.People()
	for _, p := range people {
		if p.Role == 0 && !p.Disabled {
			out = append(out, personName(p.Handle))
		}
	}
	return out
}

type attentionPageData struct {
	pageData
	Crumbs []Crumb
	Queue  attentionQueue
}

// attentionPage lists every item in the queue.
func (h *homePages) attentionPage(w http.ResponseWriter, r *http.Request) {
	snap := h.readAttention(r)
	h.render(w, "attention.html", &attentionPageData{
		pageData: h.head(r, "dashboard").under("/"),
		Crumbs:   []Crumb{{Label: "Dashboard", Href: "/"}, {Label: "Needs attention"}},
		Queue:    queueOf(snap),
	})
}

// attentionCount serves the header pill fragment. It is read lazily after page load so
// no page render waits on it. A failed request leaves the previous pill in place; the
// fragment never reports zero for a read that did not happen.
func (h *homePages) attentionCount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	snap := h.readAttention(r)
	h.render(w, "attention-pill", struct {
		Count int
		Level string
	}{len(snap.Items), highestLevel(snap.Items)})
}

// readDeploys reads the sent deploy records of the host that deploys each stack.
// One unreadable stack makes the whole set unavailable rather than partial.
func (h *homePages) readDeploys(stacks []*store.Stack) ([]findings.Deploy, bool) {
	var out []findings.Deploy
	hostName := h.hostNamer()
	for _, st := range stacks {
		host, hosted := h.Deploys.Host(st)
		if !hosted {
			continue
		}
		recs, err := h.Deploys.Requests.Store.ListSince(st.ID, st.CreatedAt)
		if err != nil {
			return nil, true
		}
		name := hostName(host)
		for _, rec := range recs {
			if rec.Host == host && rec.State != hostdeploy.StateReviewed {
				out = append(out, findings.Deploy{Stack: h.at(st), HostName: name, Record: rec})
			}
		}
	}
	return out, false
}

// readNoted reads what each stack's host last said is unknown. It reports a
// stack whose note cannot be read, as an unreadable record is.
func (h *homePages) readNoted(stacks []*store.Stack) ([]findings.Noted, bool) {
	var out []findings.Noted
	hostName := h.hostNamer()
	for _, st := range stacks {
		host, hosted := h.Deploys.Host(st)
		if !hosted {
			continue
		}
		noted, err := h.Deploys.Requests.Store.Noted(st.ID)
		if err != nil {
			return nil, true
		}
		if len(noted.Items) > 0 {
			out = append(out, findings.Noted{Stack: h.at(st), HostName: hostName(host), Host: host, Born: st.CreatedAt, Noted: noted})
		}
	}
	return out, false
}
