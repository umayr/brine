package web

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Needs attention is what internal/findings judges to be wrong, as a page shows
// it: its link and button, its order, and what a role may see. The items about
// drafts, people and the switches are made here, as they are about who is
// signed in and what the pages offer. attention_answer.go gives a program the
// same.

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
	// code, about and sinceIs are what a program is told in place of the words
	// and the link.
	code    findings.Kind
	about   findings.Subject
	sinceIs findings.When
	// Stacks are those that one row stands for, each with where it leads.
	Stacks []attentionStack
	// identity and occurrence are what hiding it goes by, records what hides
	// it now, and Hide the menu of one that whoever looks may hide.
	identity   findings.Identity
	occurrence []string
	records    []hidden.Record
	Hide       *hideMenu
}

type attentionStack struct {
	Name, On, Href string
	Hide           *hideMenu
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

// Level is the item's alert level: something wrong, not known, waiting for a
// person, or only news.
func (i attentionItem) Level() string {
	switch {
	case i.Href == peopleHref:
		return levelWaiting
	case i.Sev == attentionErr:
		return levelWrong
	case i.Sev == attentionUnknown:
		return levelUnknown
	}
	switch i.Kind {
	case "Waiting for approval", "Approval expired", "Draft to review", "Drafts to review", "Proposal to review", "Proposals to review", "Backup overdue", "Trigger expired", "No backup":
		return levelWaiting
	case "Webhook retrying", "Moving to another host":
		return levelInfo
	}
	return levelWrong
}

// rank orders the queue: wrong, not known, waiting, news; a failure before a
// warning.
func (i attentionItem) rank() int {
	switch i.Level() {
	case "wrong":
		if i.Sev == attentionErr {
			return 0
		}
		return 1
	case "unknown":
		return 2
	case "waiting":
		return 3
	}
	return 4
}

// Actions is the one thing the item's alert offers.
func (i attentionItem) Actions() []alertAction {
	if i.Href == "" {
		return nil
	}
	return []alertAction{{Label: i.Action, Href: i.Href, Aria: i.Action + ": " + i.Title + " " + i.Kind, Plan: i.Action == "Plan",
		Named: i.Action == "Open" || i.Action == "Open move"}}
}

// highestLevel is the level the header's count shows.
func highestLevel(items []attentionItem) string {
	level := levelInfo
	for _, item := range items {
		switch l := item.Level(); {
		case l == levelWrong:
			return levelWrong
		case levelRank[l] < levelRank[level]:
			level = l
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
	// HooksMissing says the store of webhooks, alerts and schedules could not be
	// opened; for the owner only.
	HooksMissing bool
	// SwitchesDamaged says the saved switches cannot be used; for the owner only.
	SwitchesDamaged bool
	// PeopleLow says the list of people who signed in can take only PeopleFree
	// more without a role; for the owner only.
	PeopleLow  bool
	PeopleFree int
	// Newcomers are those who signed in and wait for a role; for the owner
	// only. It is no alert. NewcomerIDs tell them apart.
	Newcomers, NewcomerIDs []string
	// HiddenUnreadable says the hidden messages cannot be read.
	HiddenUnreadable bool
	// PeopleUnread says they could not be read; a program is told so.
	PeopleUnread bool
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
	return in.queue(findings.Judge(in.Facts, in.Now).Findings)
}

// oneRowOfNoBackup is items as a page lists them: the stacks with no backup are
// one row, so that they do not fill the page, unless there is only one. A
// program is told of each.
func oneRowOfNoBackup(items []attentionItem) []attentionItem {
	of := func(i attentionItem) bool { return i.code == findings.StackNoBackup }
	first := slices.IndexFunc(items, of)
	var stacks []attentionStack
	var keys []string
	for _, item := range items {
		if of(item) {
			stacks = append(stacks, attentionStack{Name: item.Title, On: item.On(), Href: item.Href, Hide: item.Hide})
			if item.Hide != nil {
				keys = append(keys, item.Hide.Keys)
			}
		}
	}
	if len(stacks) < 2 {
		return items
	}
	row := items[first]
	row.Hide = nil
	if len(keys) > 0 {
		row.Hide = hideMenuOf("hide-stacks", fmt.Sprintf("%d stacks %s", len(stacks), row.Kind), keys...)
	}
	row.Title, row.Meta, row.Reason, row.Href, row.Action = fmt.Sprintf("%d stacks", len(stacks)), "", "", "", ""
	row.about, row.Stacks = findings.Subject{}, stacks
	out := slices.DeleteFunc(slices.Clone(items), of)
	return slices.Insert(out, first, row)
}

// queue is found and what a page adds to it, in the order of the queue.
func (in attentionInput) queue(found []findings.Finding) []attentionItem {
	items := in.ownItems()
	for i := range items {
		if items[i].identity == (findings.Identity{}) {
			items[i].identity = findings.Finding{Kind: items[i].code, Subject: items[i].about}.Identity()
		}
	}
	for _, f := range found {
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
		add(attentionItem{Sev: attentionWarn, Title: "People", Kind: "Waiting list nearly full", Reason: fmt.Sprintf("Room for %d more. After that, a new person replaces the one who waited longest.", in.PeopleFree), Href: peopleHref, Action: "Open", At: in.Now,
			code: findings.PeopleListNearlyFull, about: findings.Subject{Name: "People"}, sinceIs: findings.Judged})
	}
	if n := len(in.Newcomers); n > 0 {
		// The title is never a person's name: the dashboard takes a title to be a stack's or a host's.
		kind := in.Newcomers[0] + " waits for access"
		if n > 1 {
			kind = fmt.Sprintf("%d people wait for access", n)
		}
		add(attentionItem{Sev: attentionWarn, Title: "People", Kind: kind, Href: peopleHref, Action: "Open", At: in.Now,
			code: findings.PeopleWaiting, about: findings.Subject{Name: "People"}, sinceIs: findings.Judged, occurrence: in.NewcomerIDs})
	}
	if in.HiddenUnreadable {
		add(attentionItem{Sev: attentionUnknown, Title: "Hidden messages", Kind: "unreadable",
			Reason: hidden.File + " in Brine's data folder cannot be used, so nothing is hidden and nothing can be. Remove it to start over.", At: in.Now,
			code: findings.HiddenUnreadable, about: findings.Subject{Name: "Hidden messages"}, sinceIs: findings.Judged})
	}

	if in.HooksMissing {
		add(attentionItem{Sev: attentionErr, Title: "Alerts and schedules", Kind: "Not running", Reason: "Their storage could not be opened when Brine started, so no alert is sent, no schedule runs and no app is started again. Brine's log says why.", Href: "/settings/webhooks", Action: "Open", At: in.Now,
			code: findings.SchedulesNotRunning, about: findings.Subject{Name: "Alerts and schedules"}, sinceIs: findings.Judged})
	}
	if in.SwitchesDamaged {
		add(attentionItem{Sev: attentionUnknown, Title: "Settings", Kind: "Switches unreadable", Reason: "switches.json cannot be used, so webhooks, the console and the Prometheus page are off and no backup is removed.", Href: "/settings/general", Action: "Open", At: in.Now,
			code: findings.SwitchesUnreadable, about: findings.Subject{Name: "Settings"}, sinceIs: findings.Judged})
	}
	return append(items, in.Drafts...)
}

// item is a finding as the page shows it.
func (in attentionInput) item(f findings.Finding) attentionItem {
	item := attentionItem{Sev: string(f.Severity), Title: f.Subject.Name, Kind: f.Word, Reason: f.Reason, Since: f.Ended,
		At: f.Since, AtLabel: atLabels[f.SinceIs], Meta: metaOf(f), Other: f.Other,
		code: f.Kind, about: f.Subject, sinceIs: f.SinceIs, identity: f.Identity(), occurrence: f.Occurrence}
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
// as itself, and not of a stack as a whole. A job's run may have left none.
func oneContainer(f findings.Finding) bool {
	return ofContainers[f.Kind] && (f.Subject.Job != "" && f.Subject.Container != "" || f.Subject.Stack == "")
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
	}
	switch f.Kind {
	case findings.DataUnknown, findings.SnapshotNotDeleted, findings.SnapshotRemovalUnknown, findings.JobNotStarted:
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
	case findings.InventoryUnavailable, findings.DeployRecordsUnavailable:
		return "/stacks", "Open"
	case findings.StackUnreadable, findings.GitSyncFailed, findings.DataUnknown, findings.NotNowForADay:
		return stack, "Open"
	case findings.DeployFailed, findings.DeployCancelled, findings.DeployUnknown, findings.SnapshotNotDeleted, findings.SnapshotRemovalUnknown:
		return stack + "?tab=history", "Open"
	case findings.StackNoBackup:
		return stack + "?tab=backups", "Open"
	case findings.JobNotStarted, findings.JobOverdue:
		return stack + "?tab=jobs", "Open"
	case findings.ContainersSetAside:
		return stack, "Recover"
	case findings.ChangedOutside, findings.AutoDeployFailed, findings.AutoDeployRefused, findings.AutoDeployUnknown:
		return stack, "Plan"
	case findings.MoveRunning, findings.MoveWaiting, findings.MoveUnknown:
		return stack + "/move", "Open move"
	case findings.ApprovalWaiting, findings.ApprovalExpired:
		return stack + "?review=waiting", "Review"
	case findings.RoutineWaiting:
		return "/routines/" + url.PathEscape(f.Routine), "Open"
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
	// Hidden are those of both that a person has hidden.
	Hidden []attentionItem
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
	return h.attentionOf(r, h.inventory(r.Context()), reading...)
}

// inventory is one reading of the stacks, for a request that uses it in more
// than one place.
type inventory struct {
	stacks     []*store.Stack
	unreadable []store.UnreadableStack
	err        error
}

// inventory is the stacks ctx's request may be shown: all of them, or a held
// person's, among which no unreadable one is counted.
func (h *Handler) inventory(ctx context.Context) inventory {
	stacks, unreadable, err := h.Stacks.ListAll()
	if auth.Held(ctx) {
		stacks, unreadable = theirStacks(ctx, stacks), nil
	}
	return inventory{stacks, unreadable, err}
}

// attentionOf is readAttention with the stacks already read.
func (h *homePages) attentionOf(r *http.Request, inv inventory, reading ...string) attentionSnapshot {
	see, done := h.pageSight(r)
	defer done()
	in, containers := h.gather(r.Context(), see, inv, reading...)
	snap := attentionSnapshot{Stacks: in.Stacks, Containers: containers}
	snap.Input = in
	snap.Items = buildAttention(in)
	if auth.Held(r.Context()) {
		snap.Items = h.heldItems(r.Context(), in, snap.Items)
	}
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
	all := snap.Items
	snap.Items = nil
	for _, item := range all {
		if h.hides(&item, in.Now) {
			snap.Hidden = append(snap.Hidden, item)
			continue
		}
		if h.mayHide(r, item) {
			key := item.message().Key()
			item.Hide = hideMenuOf("hide-"+key, item.Title+" "+item.Kind, key)
		}
		if item.Other {
			snap.Others = append(snap.Others, item)
		} else {
			snap.Items = append(snap.Items, item)
		}
	}
	snap.NotRead, snap.Reread = hostsNotRead(in, in.Now)
	return snap
}

// sight is what of the facts whoever asks is given; what is not is not read.
// The stacks, their containers, auto-deploys, moves and waiting plans are for
// everyone who is let in.
type sight struct {
	// records are the deploy records, what the last checks found, the triggers
	// and the stacks' backups.
	records bool
	// triggers is what is said of the incoming triggers themselves. They are read
	// with records all the same, as the stacks' backups go by them.
	triggers bool
	// alerts are the alert destinations, deliveries the outgoing webhooks and
	// backups Brine's backup of itself.
	alerts, deliveries, backups bool
	hosts, disks                bool
	drafts, people, switches    bool
	audit                       bool
	// held has this machine's containers be the last reading there is, so that
	// no engine is asked, as a scrape must not.
	held bool
}

// session reports whether r is of a browser session that lasts, and holds it
// until done.
func (h *homePages) session(r *http.Request) (ok bool, done func()) {
	if auth.CookieAuthenticated(r) {
		if _, release, ok := h.Auth.SessionContext(r); ok {
			return true, release
		}
	}
	return false, func() {}
}

// pageSight is what the pages and the pill show of r.
func (h *homePages) pageSight(r *http.Request) (sight, func()) {
	records, done := h.session(r)
	return sight{records: records, triggers: records, alerts: records, deliveries: true, backups: true, hosts: h.fleetOn(r), disks: h.liveAllowed(r),
		drafts: auth.IsOwner(r) && auth.CookieAuthenticated(r), people: auth.IsOwner(r), switches: auth.IsOwner(r), audit: auth.IsAccount(r)}, done
}

// gather reads what see gives of the facts, and waits for no host: the runs of
// jobs that have to be read are read beside. containers are this machine's as
// its engine gave them.
func (h *homePages) gather(ctx context.Context, see sight, inv inventory, reading ...string) (attentionInput, []engine.ContainerInfo) {
	in := attentionInput{Now: time.Now().UTC()}
	in.Off = h.warningsOff()
	in.PendingAfter = h.Deploys.PendingAfter()
	in.Names, in.Labels = namer(h.hostNamer()), map[string]string{}
	for _, st := range inv.stacks {
		in.Labels[h.at(st)] = h.label(st)
	}
	if see.drafts {
		in.Drafts = h.accounts.draftAttention(in.Now)
	}
	var containers []engine.ContainerInfo
	stacks := inv.stacks
	in.Unreadable = inv.unreadable
	in.StacksRead = readOf(inv.err)
	var unreadPlans bool
	in.Waiting, unreadPlans = h.deploys.waitingPlans(stacks, in.Now)
	for _, st := range stacks {
		if m, err := h.moves.moveOf(st); err != nil || m != nil {
			in.Moves = append(in.Moves, findings.Move{Stack: h.at(st), View: m, Err: err})
		}
	}
	// A routine is not shown to who has chosen stacks, and nor is its wait.
	in.RoutinesRead = findings.Done
	if _, bound := auth.Bounds(ctx); !bound && !auth.Held(ctx) {
		in.Asking, in.RoutinesRead = h.askingRoutines()
	}
	var err error
	var local fleet.Reading
	live := liveOf(ctx)
	switch {
	case see.held:
		local, in.ContainersRead = h.heldLocal(in.Now)
	case live != nil && live.reading:
		// One that has not answered yet is not one that failed.
		in.ContainersRead = findings.Unread
	default:
		if live != nil {
			local, err = live.local, live.containersErr
		} else {
			local, err = h.engines.ReadContainers(ctx, hostdeploy.LocalHost)
		}
		in.ContainersRead = readOf(err)
	}
	// A held person is told of their own containers and hosts, and of a machine
	// that has none of their stacks nothing at all.
	held := auth.Held(ctx)
	theirs := map[string]map[string]bool{}
	if held {
		theirs = namesByHost(inv.stacks)
		local.Containers = theirContainers(theirs[hostdeploy.LocalHost], local.Containers)
		if len(theirs[hostdeploy.LocalHost]) == 0 {
			local, in.ContainersRead = fleet.Reading{}, findings.Done
		}
	}
	if in.ContainersRead == findings.Failed {
		in.Local, in.Machine = local, h.machineName(ctx)
	}
	// Only what this read gave is judged, never what an earlier one found.
	if in.ContainersRead == findings.Done {
		containers = slices.Clone(local.Containers)
	}
	// A restart count costs one inspect per container, so read it only for the
	// containers that are restarting right now (the cache cap bounds the rest).
	var looping []int
	for i, c := range containers {
		if classifyContainer(c).Class == "restarting" {
			looping = append(looping, i)
		}
	}
	if len(looping) > 0 && !see.held {
		subset := make([]engine.ContainerInfo, len(looping))
		for j, i := range looping {
			subset[j] = containers[i]
		}
		engine.AttachRestartCounts(ctx, h.Agent.Engine(), subset)
		for j, i := range looping {
			containers[i].RestartCount = subset[j].RestartCount
		}
	}
	if in.StacksRead == findings.Failed {
		stacks = nil
	} else {
		// These are read stack by stack, so without the stacks none of them is.
		in.AutoDeploysRead, in.WaitingRead, in.MovesRead = findings.Done, findings.Done, findings.Done
		if unreadPlans {
			in.WaitingRead = findings.Failed
		}
	}
	in.Stacks, in.Containers = stacks, containers
	in.AutoDeploys = map[string]deploys.AutoDeployStatus{}
	for _, s := range in.Stacks {
		if st := h.stacks.autoStatusOf(s); st != nil {
			in.AutoDeploys[h.at(s)] = st.AutoDeployStatus
		}
	}
	if see.hosts {
		in.HostsRead, in.Hosts = findings.Done, h.fleet.dir.List()
		if held {
			in.Hosts = slices.DeleteFunc(slices.Clone(in.Hosts), func(host hosts.Host) bool { return len(theirs[host.ID]) == 0 })
		}
		names := h.hostNames(ctx)
		for i := range in.Hosts {
			in.Hosts[i].Name = names[in.Hosts[i].ID]
		}
		if len(in.Hosts) > 0 {
			in.LocalName = names[hostdeploy.LocalHost]
		}
		in.HostContainers = map[string]fleet.Reading{}
		for _, host := range in.Hosts {
			if !slices.Contains(reading, host.ID) {
				on := h.fleet.engines.Containers(host.ID)
				if held {
					on.Containers = theirContainers(theirs[host.ID], on.Containers)
				}
				in.HostContainers[host.ID] = on
			}
		}
	}

	if see.disks {
		in.Machine, in.Disks = h.machineName(ctx), map[string]*findings.Disk{}
		for _, id := range append([]string{hostdeploy.LocalHost}, slices.Collect(maps.Keys(in.HostContainers))...) {
			in.Disks[id] = h.hosts.diskRead(ctx, id)
		}
	}

	in.Containers = h.Deploys.MarkedOn(hostdeploy.LocalHost, in.Stacks, in.Containers)
	for id, on := range in.HostContainers {
		on.Containers = h.Deploys.MarkedOn(id, in.Stacks, on.Containers)
		in.HostContainers[id] = on
	}

	if see.records {
		if in.StacksRead == findings.Done {
			var unreadRecords, unreadNotes bool
			in.Deploys, unreadRecords = h.readDeploys(ctx, stacks)
			in.Changed = h.stacks.changedStacks(stacks)
			in.Noted, unreadNotes = h.readNoted(stacks)
			in.NotNowWaits = map[string]bool{}
			for _, st := range stacks {
				in.NotNowWaits[h.at(st)] = h.Deploys.AsksAgain(st)
			}
			in.DeploysRead = findings.Done
			if unreadRecords || unreadNotes {
				in.DeploysRead = findings.Failed
			}
		}
		if h.Webhooks != nil {
			var triggers []webhooks.Trigger
			triggers, err = h.Webhooks.Triggers(ctx)
			if see.triggers {
				in.Triggers, in.TriggersRead = triggers, readOf(err)
			}
			in.Automation = h.Webhooks.Health()
			if !see.triggers {
				in.Automation.Incoming = ""
			}
			if !see.deliveries {
				in.Automation.Delivery = ""
			}
			if see.alerts {
				in.Destinations, err = h.Webhooks.AlertDestinations(ctx)
				in.AlertsRead = readOf(err)
				in.AlertsLost = h.Webhooks.AlertsLost()
			}
			in.Observing = true
		}
	}
	// After the records, so that a request that they show as ended has had the
	// runs marked to be read again.
	if in.StacksRead == findings.Done {
		read := map[string][]engine.ContainerInfo{}
		if in.ContainersRead == findings.Done {
			read[hostdeploy.LocalHost] = in.Containers
		}
		for id, on := range in.HostContainers {
			if on.State == fleet.Known {
				read[id] = on.Containers
			}
		}
		in.JobRuns = h.Deploys.JobRunsSeen(stacks, read)
		// Also for who is shown no routine: it is the stack that is backed up.
		in.RoutineBacked = h.routineBackups(stacks)
	}
	in.HiddenUnreadable = h.Hidden.Unreadable()
	in.HooksMissing = see.switches && h.WebhooksFailed
	in.SwitchesDamaged = see.switches && h.Switches.Damaged() != nil
	if see.backups && h.backup() != nil {
		in.BackupInterval = h.backup().Settings().Interval
		in.Backups, err = h.backup().History()
		in.BackupsRead = readOf(err)
	}
	if see.people {
		in.PeopleFree, in.PeopleLow = h.Auth.ListRoom()
		in.Newcomers, in.NewcomerIDs, in.PeopleUnread = h.newcomers()
	}
	if see.audit {
		st := h.Audit.Status()
		in.Audit = &st
	}
	if see.deliveries && h.Webhooks != nil {
		endpoints, err := h.Webhooks.Endpoints(ctx)
		var deliveries []webhooks.Delivery
		if err == nil {
			deliveries, err = h.Webhooks.Deliveries(ctx, "")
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
				in.Deliveries = append(in.Deliveries, findings.Delivery{ID: d.ID, Endpoint: name, Status: string(d.Status), Attempts: d.Attempts, HTTPStatus: d.HTTPStatus, ErrorCategory: d.ErrorCategory, At: d.UpdatedAt})
			}
		}
	}
	return in, containers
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
func (h *Handler) newcomers() (out, ids []string, unread bool) {
	if !h.Auth.OIDCEnabled() || h.Auth.ProviderGroups() {
		return nil, nil, false
	}
	// Unread, none is named; the People page says it cannot be read.
	people, err := h.Auth.People()
	for _, p := range people {
		if p.Role == 0 && len(p.Lines) == 0 && !p.Disabled {
			out, ids = append(out, personName(p.Handle)), append(ids, p.Handle)
		}
	}
	return out, ids, err != nil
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
		Queue:    h.queueOf(r, snap),
	})
}

// attentionCount serves the header pill fragment. It is read lazily after page load so
// no page render waits on it. A failed request leaves the previous pill in place; the
// fragment never reports zero for a read that did not happen.
func (h *homePages) attentionCount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	snap := h.readAttention(r)
	items := oneRowOfNoBackup(snap.Items)
	h.render(w, "attention-pill", struct {
		Count int
		Level string
	}{len(items), highestLevel(items)})
}

// readDeploys reads the sent deploy records of the host that deploys each stack.
// One unreadable stack makes the whole set unavailable rather than partial.
func (h *homePages) readDeploys(ctx context.Context, stacks []*store.Stack) ([]findings.Deploy, bool) {
	var out []findings.Deploy
	hostName := h.hostNamer()
	for _, st := range stacks {
		host, hosted := h.Deploys.Host(st)
		if !hosted {
			continue
		}
		recs, err := h.Deploys.SeenSince(ctx, st.ID, st.CreatedAt)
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

// routineBackups are the stacks that a scheduled routine backs up. Where the
// routines cannot be read they are those that one could, as where the schedules
// cannot be read.
func (h *homePages) routineBackups(stacks []*store.Stack) map[store.StackID]bool {
	if h.Routines == nil {
		return nil
	}
	all, err := h.Routines.List()
	out := map[store.StackID]bool{}
	for _, st := range stacks {
		if err != nil {
			out[st.ID] = st.BackupJob != "" || h.Deploys.MaySaveData(st)
		} else if len(backingRoutines(all, st)) > 0 {
			out[st.ID] = true
		}
	}
	return out
}

// askingRoutines are the runs that wait for an answer.
func (h *homePages) askingRoutines() (out []findings.Asking, read findings.Read) {
	if h.Routines == nil {
		return nil, findings.Done
	}
	all, err := h.Routines.List()
	if err != nil {
		return nil, findings.Failed
	}
	for _, v := range all {
		for _, run := range v.Runs {
			i := run.Question.Item
			if run.State != routines.Asking || i >= len(run.Items) {
				continue
			}
			it := run.Items[i]
			at := it.Stack
			if st, err := h.Stacks.Get(it.ID); err == nil {
				at = h.at(st)
			}
			out = append(out, findings.Asking{Stack: at, Routine: v.ID, Name: v.Name, Since: it.Ended,
				Question: run.ID + ":" + strconv.Itoa(run.Question.Number)})
		}
	}
	return out, findings.Done
}
