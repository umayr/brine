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

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Attention severities. Unknown is its own severity: it is never counted as failed
// and never as fine.
const (
	attentionErr     = "err"
	attentionUnknown = "unknown"
	attentionWarn    = "warn"
)

// kindUnavailable is the item for an inventory that could not be read,
// kindNotRead the one for a host whose containers could not, and kindEngineDown
// the one for a host whose engine does not answer.
const (
	kindUnavailable = "Inventory unavailable"
	kindNotRead     = "Containers not read"
	kindEngineDown  = "Engine unavailable"
)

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

func severityRank(sev string) int {
	switch sev {
	case attentionErr:
		return 0
	case attentionUnknown:
		return 1
	}
	return 2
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

// stackDeploy is one deploy record of the host that deploys Stack.
// An item's stack is its "host/name", as its address ends.
type stackDeploy struct {
	Stack, HostName string
	Record          *hostdeploy.Record
}

// deployAttention is the item for a stack whose newest deploy record did not
// end cleanly, with the host's own words. A request still waiting for an answer
// within the timeout, a success and a fenced request (nothing ran) are none.
func deployAttention(d stackDeploy, now time.Time, pendingAfter time.Duration) (attentionItem, bool) {
	r := d.Record
	item := attentionItem{Title: d.Stack, Href: stackHref(d.Stack) + "?tab=history", Action: "Open", At: r.UpdatedAt}
	switch r.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return item, false
	case "", hostdeploy.OutcomeRunning:
		if r.Fenced || now.Sub(d.Record.Sent()) <= pendingAfter {
			return item, false
		}
		item.Sev, item.Kind, item.At = attentionUnknown, outcomeWords(r), d.Record.Sent()
		item.Reason = "No outcome was received from " + d.HostName + ". Open the stack's history to ask again before retrying."
	case hostdeploy.OutcomeUnknown:
		item.Sev, item.Kind, item.Reason = attentionUnknown, outcomeWords(r), OutcomeReason(r)
		if r.Acknowledged {
			item.Reason += " The outcome was acknowledged."
		}
	default:
		if r.Fenced {
			return item, false
		}
		item.Sev, item.Kind, item.Reason = attentionErr, outcomeWords(r), OutcomeReason(r)
	}
	return item, true
}

// saveKey marks a stack's saves of its data apart from its deploys and jobs.
// No job's name has a NUL.
const saveKey = "\x00\x00save"

// hookOutcome is one webhook delivery as persisted.
type hookOutcome struct {
	Endpoint, Status, ErrorCategory string
	Attempts, HTTPStatus            int
	At                              time.Time
}

// attentionInput is everything the queue is built from. Each source reports its own
// unavailability so one unreadable source never hides, or fakes, another.
type attentionInput struct {
	Now time.Time
	// Paired are the paired hosts, which a stack's host is named by, and Labels
	// what an item calls a stack that is named with its host.
	Names  hosts.Namer
	Labels map[string]string

	StacksUnavailable, ContainersUnavailable bool
	// Local is this machine's read when ContainersUnavailable.
	Local fleet.Reading
	// Changed is the stacks changed outside Brine, and AutoFailed an auto-deploy
	// that failed, was refused or whose outcome is not known.
	Changed    []string
	AutoFailed map[string]autoStatus
	// LocalName is Brine's own host's name, set when more than one is shown.
	LocalName  string
	Stacks     []*store.Stack
	Containers []engine.ContainerInfo
	// Unreadable are the stacks that are not in Stacks, as their data cannot
	// be read.
	Unreadable []store.UnreadableStack

	// Hosts are the paired hosts, for the owner only, as the directory knows them.
	Hosts []hosts.Host
	// HostContainers is Brine's newest read of each host's containers, by host
	// ID, from reads already made by pages and the background watcher.
	HostContainers map[string]fleet.Reading
	// Disks are the full engine disks by host ID, Brine's own machine's too,
	// and Machine is what the pages call that one.
	Disks   map[string]*fullDisk
	Machine string

	// Deploys are the records of the host that deploys each stack, Brine's own
	// agent included; reviewed requests that were never sent are left out.
	Deploys            []stackDeploy
	DeploysUnavailable bool
	// Waiting are the plans that wait for a second person.
	Waiting []waitingPlan
	// Moves are the items of stacks being moved to another host.
	Moves []attentionItem
	// Drafts are the items of what agents proposed, for the owner only.
	Drafts []attentionItem
	Noted  []stackNoted
	// StackBackups are the stacks' scheduled backup jobs, which are not
	// Brine's backup of itself (Backups below).
	StackBackups            []stackBackup
	StackBackupsUnavailable bool
	PendingAfter            time.Duration // an unfinished attempt older than this is an unknown outcome

	// Triggers are the incoming triggers, for the owner only.
	Triggers            []webhooks.Trigger
	TriggersUnavailable bool
	// Automation is the health of the webhook workers, for the owner only.
	Automation webhooks.Health

	Hooks            []hookOutcome
	HooksUnavailable bool

	// Alerts are the alert destinations, for the owner only.
	Alerts            []webhooks.AlertDestination
	AlertsUnavailable bool
	AlertsLost        bool
	// SwitchesDamaged says the saved switches cannot be used; for the owner only.
	SwitchesDamaged bool
	// Observing says alerts are made of the containers of each host.
	Observing bool

	// Backups is every recorded snapshot outcome; BackupInterval is the configured
	// schedule (0: manual only, so nothing can be overdue).
	Backups            []backup.Record
	BackupInterval     time.Duration
	BackupsUnavailable bool
	// PeopleLow says the list of people who signed in can take only PeopleFree
	// more without a role; for the owner only.
	PeopleLow  bool
	PeopleFree int
	// Newcomers are those who signed in and wait for a role; for the owner
	// only. It is no alert.
	Newcomers []string
	// Audit is the audit log status; nil when it was not read (not the owner).
	Audit *audit.Status
	// toldJobs and ours are set by buildAttention: see containerPlace.
	toldJobs, ours map[string]bool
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

// at is the "host/name" of a stack of host, "" for this machine.
func (in attentionInput) at(host, name string) string {
	return hosts.StackAt(in.Names, storedHost(host), name)
}

// title is what an item calls the stack at "host/name".
func (in attentionInput) title(at string) string {
	_, name, _ := strings.Cut(at, "/")
	return cmp.Or(in.Labels[at], name)
}

// buildAttention turns the observed signals into the severity-ordered queue.
func buildAttention(in attentionInput) []attentionItem {
	var items []attentionItem
	add := func(item attentionItem) { items = append(items, item) }

	if in.StacksUnavailable {
		add(attentionItem{Sev: attentionErr, Title: "Stacks", Kind: kindUnavailable, Reason: "No current inventory was returned.",
			Href: "/stacks", Action: "Open", At: in.Now})
	}
	if in.ContainersUnavailable {
		item := containersNotRead(in.Machine, hostdeploy.LocalHost, in.Local)
		// A paired host's agent says that its engine is down. Of this machine the
		// failed read does, agent or none, and it is as wrong.
		if in.Local.Why == fleet.EngineDown {
			item.Sev, item.Kind = attentionErr, kindEngineDown
		}
		add(item)
	}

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

	for _, s := range in.Unreadable {
		at := in.at(s.Host, s.Name)
		add(attentionItem{Sev: attentionUnknown, Title: in.title(at), Kind: "Stack data unreadable", Reason: "Auto-deploy, triggers and schedules skip it. Its containers may still run.", Href: stackHref(at), Action: "Open", At: in.Now})
	}

	latestDeploy := map[string]stackDeploy{}
	for _, d := range in.Deploys {
		// Neither a job nor a save is a deploy: none hides another's failure.
		key := d.Stack
		if job, _ := d.Record.Job(); job != "" {
			key += "\x00" + job
		} else if d.Record.ActionName() == hostdeploy.ActionSave {
			key += saveKey
		}
		if cur, ok := latestDeploy[key]; !ok || d.Record.Sent().After(cur.Record.Sent()) {
			latestDeploy[key] = d
		}
	}
	// A backup's own item stands for the record of what it ran.
	backupItems := stackBackupAttention(in)
	covered := map[string]bool{}
	for _, b := range in.StackBackups {
		if _, _, _, _, ok := stackBackupConcern(b, in.Now); ok {
			if b.Schedule.SavesData() {
				covered[b.Stack+saveKey] = true
			} else {
				covered[b.Stack+"\x00"+b.Schedule.Job] = true
			}
		}
	}
	in.toldJobs = map[string]bool{}
	for key, d := range latestDeploy {
		if covered[key] && d.Record.Actor == deploys.BackupActor {
			continue
		}
		if item, ok := deployAttention(d, in.Now, in.PendingAfter); ok {
			item.Title = in.title(d.Stack)
			item.Reason += " Sent by " + d.Record.Actor + " to " + d.HostName + "."
			add(item)
			in.toldJobs[key] = true
		}
	}
	if in.DeploysUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Deploy records", Kind: "Unavailable", Reason: "Recorded deploy outcomes could not be read, so none can be assumed fine.", Href: "/stacks", Action: "Open", At: in.Now})
	}

	for key := range covered {
		in.toldJobs[key] = true
	}
	if !in.StacksUnavailable {
		in.ours = map[string]bool{}
		for _, s := range in.Stacks {
			in.ours[in.at(s.Host, s.Name)] = true
		}
		for _, s := range in.Unreadable {
			in.ours[in.at(s.Host, s.Name)] = true
		}
	}

	if !in.ContainersUnavailable {
		known := map[string]bool{}
		for _, s := range in.Stacks {
			known[in.at(s.Host, s.Name)] = true
		}
		items = append(items, containerAttention(in.Containers, known, containerPlace{
			Prefix: in.at("", ""), Title: in.title,
			Href: func(c engine.ContainerInfo) string { return "/containers/" + url.PathEscape(c.ID) },
			Told: in.toldJobs, Ours: in.ours, Named: in.LocalName,
		})...)
	}

	unobserved := func(host, href string, containers int) {
		if in.Observing && containers > webhooks.MaxObserved {
			add(attentionItem{Sev: attentionUnknown, Title: host, Kind: "Containers are not observed",
				Reason: fmt.Sprintf("It has %d containers, and Brine observes at most %d on a host. It tells of no broken app there and restarts none.", containers, webhooks.MaxObserved),
				Href:   href, Action: "Open", At: in.Now})
		}
	}
	unobserved(cmp.Or(in.LocalName, "Containers"), "/containers", len(in.Containers))
	for _, h := range in.Hosts {
		if read := in.HostContainers[h.ID]; read.State == fleet.Known {
			unobserved(h.Name, "/containers?host="+h.ID, len(read.Containers))
		}
	}

	for _, s := range in.Stacks {
		if s.Git == nil || s.Git.SyncError == "" {
			continue
		}
		at := in.at(s.Host, s.Name)
		item := attentionItem{Sev: attentionWarn, Title: in.title(at), Kind: "Git sync failed", Reason: store.RedactURLs(s.Git.SyncError), Href: stackHref(at), Action: "Open"}
		if s.Git.LastSyncAt != nil && !s.Git.LastSyncAt.IsZero() {
			item.At, item.AtLabel = *s.Git.LastSyncAt, "last sync"
		}
		add(item)
	}

	for _, at := range in.Changed {
		add(attentionItem{Sev: attentionErr, Title: in.title(at), Kind: "changed outside Brine", Reason: "The last check found containers that differ from what Brine deployed.", Href: stackHref(at), Action: "Plan"})
	}
	for _, s := range in.Stacks {
		at := in.at(s.Host, s.Name)
		if status, ok := in.AutoFailed[at]; ok {
			sev := attentionErr
			if status.State == "unknown" {
				sev = attentionUnknown
			}
			add(attentionItem{Sev: sev, Title: in.title(at), Kind: "auto-deploy " + status.State, Reason: status.Why(), Href: stackHref(at), Action: "Plan", At: status.At})
		}
	}

	items = append(items, in.Moves...)
	for _, w := range in.Waiting {
		item := attentionItem{Sev: attentionWarn, Title: in.title(w.Stack), Kind: "Waiting for approval", Reason: "Planned by " + w.PlannedBy + ". Another person has to approve it.",
			Href: stackHref(w.Stack) + "?review=waiting", Action: "Review", At: w.At, AtLabel: "planned"}
		if w.Expired {
			item.Kind, item.Reason = "Approval expired", "The automatic deploy was not approved in 7 days, so this commit is not deployed. Plan again."
		}
		add(item)
	}

	newestHook := map[string]hookOutcome{}
	for _, o := range in.Hooks {
		if cur, ok := newestHook[o.Endpoint]; !ok || o.At.After(cur.At) {
			newestHook[o.Endpoint] = o
		}
	}
	for endpoint, o := range newestHook {
		reason := o.ErrorCategory
		if o.HTTPStatus != 0 {
			reason = fmt.Sprintf("HTTP %d", o.HTTPStatus)
			if o.ErrorCategory != "" {
				reason += " · " + o.ErrorCategory
			}
		}
		item := attentionItem{Sev: attentionWarn, Title: endpoint, Reason: reason, Href: "/settings/webhooks", Action: "Open", At: o.At}
		switch {
		case o.Status == "exhausted":
			item.Kind = "Webhook delivery failed"
			item.Meta = fmt.Sprintf("%d attempts", o.Attempts)
		case o.Status == "pending" && o.Attempts > 0 && reason != "":
			item.Kind = "Webhook retrying"
			item.Meta = fmt.Sprintf("attempt %d", o.Attempts)
		default:
			continue
		}
		if item.Reason == "" {
			item.Reason = "No delivery detail was recorded."
		}
		add(item)
	}
	if in.SwitchesDamaged {
		add(attentionItem{Sev: attentionUnknown, Title: "Settings", Kind: "Switches unreadable", Reason: "switches.json cannot be used, so webhooks, the console and the Prometheus page are off and no backup is removed.", Href: "/settings/general", Action: "Open", At: in.Now})
	}
	if in.AlertsLost {
		add(attentionItem{Sev: attentionUnknown, Title: "Alerts", Kind: "An alert was lost", Reason: "An alert could not be recorded or sent. Check Brine's log.", Href: "/settings/alerts", Action: "Open", At: in.Now})
	}
	for _, d := range in.Alerts {
		if d.Broken {
			add(attentionItem{Sev: attentionUnknown, Title: d.Name, Kind: "Alert destination unreadable", Reason: d.Error, Href: "/settings/alerts", Action: "Open", At: in.Now})
		} else if d.Error != "" {
			add(attentionItem{Sev: attentionWarn, Title: d.Name, Kind: "Alerts not delivered", Reason: d.Error, Href: "/settings/alerts", Action: "Open", At: d.FailedAt})
		}
	}
	if in.AlertsUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Alerts", Kind: "Unavailable", Reason: "The alert destinations could not be read, so none can be assumed to work.", Href: "/settings/alerts", Action: "Open", At: in.Now})
	}
	if a := in.Audit; a != nil {
		if a.WriteFailed {
			add(attentionItem{Sev: attentionErr, Title: "Audit log", Kind: "Cannot record", Reason: "The last attempt to write the audit log failed, so recent operations may not be recorded. Operations continue; check disk space and permissions on the host.", Href: "/settings/audit", Action: "Open", At: in.Now})
		}
		if a.State == audit.StateUnavailable {
			add(attentionItem{Sev: attentionUnknown, Title: "Audit log", Kind: "Unavailable", Reason: a.Reason + " Operations continue, but their records may be missing.", Href: "/settings/audit", Action: "Open", At: in.Now})
		}
	}
	if in.HooksUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Webhook delivery history", Kind: "Unavailable", Reason: "Recorded deliveries could not be read, so none can be assumed fine.", Href: "/settings/webhooks", Action: "Open", At: in.Now})
	}

	items = append(items, in.Drafts...)
	items = append(items, unknownDataAttention(in.Deploys, in.Noted, in.title)...)
	items = append(items, stuckRemovalAttention(in.Deploys, in.title)...)
	items = append(items, interruptedAttention(in, latestDeploy)...)
	items = append(items, triggerAttention(in)...)
	items = append(items, backupAttention(in)...)
	items = append(items, backupItems...)
	items = append(items, hostAttention(in)...)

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

// reasonLimit is how many containers a stack's reason names.
const reasonLimit = 6

type containerProblem struct {
	Sev, Kind, Name, Status string
	Words, Since            string
}

// problemOf reports whether a container belongs in the queue: what containerSays
// finds wrong or not known. One that was stopped is no problem.
func problemOf(c engine.ContainerInfo) (containerProblem, bool) {
	state, level, words := containerSays(c)
	p := containerProblem{Name: c.Name, Status: c.Status + healthNote(c) + restartNote(c), Since: since(c), Words: words}
	if level == "" {
		return p, false
	}
	cl := classifyContainer(c)
	p.Sev, p.Kind = attentionWarn, cl.Label
	switch {
	case state == "err":
		p.Sev = attentionErr
	case level == levelUnknown:
		p.Sev = attentionUnknown
		if c.State == "exited" {
			p.Kind = "Exit code unknown"
		} else if c.State == "unknown" || c.State == "unreachable" {
			p.Kind = "State unknown"
		}
	}
	return p, true
}

// since is when a container ended, in the engine's words, or empty. The uptime
// of a running container says nothing of when it turned unhealthy.
func since(c engine.ContainerInfo) string {
	i := strings.LastIndex(c.Status, ") ")
	if i < 0 || !strings.HasSuffix(c.Status, " ago") || (c.State != "exited" && c.State != "restarting") {
		return ""
	}
	rest := c.Status[i+2:]
	return strings.ToLower(rest[:1]) + rest[1:]
}

// containerPlace is where a list of containers was read: this host (no Host),
// or a paired host.
type containerPlace struct {
	Host string // the paired host's name; empty for this host
	// Named is this host's name, set when more than one host is shown.
	Named string
	Href  func(engine.ContainerInfo) string
	// Prefix is what stands before a stack's name in its "host/name" on this
	// host, and Title what an item calls the stack.
	Prefix string
	Title  func(at string) string
	// Told is each stack and job, joined by a NUL, that a request's own item
	// already names.
	Told map[string]bool
	// Ours is every stack of Brine's, on any host; nil when they could not be
	// read, and then no container is said to be another's.
	Ours map[string]bool
}

func (p containerPlace) other(stack string) bool { return p.Ours != nil && !p.Ours[stack] }

// past reports an end with an error that is a week old and not of a stack of
// Brine's. Only the Containers page goes on showing it.
func (p containerPlace) past(c engine.ContainerInfo, stack string, problem containerProblem) bool {
	return problem.Sev == attentionErr && p.other(stack) && engine.EndedAgo(c.Status) >= 7*24*time.Hour
}

// containerAttention is an item for each stack with a container problem, in the
// words of the stack's row, and for each other container with one. known names
// the stacks whose containers are grouped.
func containerAttention(containers []engine.ContainerInfo, known map[string]bool, place containerPlace) []attentionItem {
	type stackProblems struct {
		problems   []containerProblem
		containers []engine.ContainerInfo
		running    int
	}
	byStack := map[string]*stackProblems{}
	var stackOrder []string
	var items []attentionItem
	host := cmp.Or(place.Host, place.Named)
	add := func(item attentionItem, parts ...string) {
		if host != "" {
			parts = append(parts, "on "+host)
		}
		item.Meta = strings.Join(parts, " ")
		items = append(items, item)
	}
	title := place.Title
	if title == nil {
		title = attentionInput{}.title
	}
	for _, c := range containers {
		// interruptedAttention reports these: they are neither strays nor
		// stopped services.
		if engine.SetAside(c) {
			continue
		}
		if stack, job := c.Labels["dill.job-stack"], c.Labels["dill.job-name"]; stack != "" && job != "" {
			at := place.Prefix + stack
			if p, ok := problemOf(c); ok && !place.Told[at+"\x00"+job] && !place.past(c, at, p) {
				kind := "Job " + strings.ToLower(p.Kind)
				if p.Sev == attentionErr {
					kind = "Job failed"
				}
				add(attentionItem{Sev: p.Sev, Title: title(at), Kind: kind, Reason: p.Status, Since: p.Since, Href: place.Href(c), Action: "Open", Other: place.other(at)}, "Job "+job)
			}
			continue
		}
		at := place.Prefix + c.Stack
		managedKnown := c.Stack != "" && known[at]
		if managedKnown {
			sp := byStack[at]
			if sp == nil {
				sp = &stackProblems{}
				byStack[at] = sp
				stackOrder = append(stackOrder, at)
			}
			sp.containers = append(sp.containers, c)
			if c.State == "running" {
				sp.running++
			}
		}
		p, ok := problemOf(c)
		if !ok || place.past(c, at, p) {
			continue
		}
		if managedKnown {
			byStack[at].problems = append(byStack[at].problems, p)
			continue
		}
		var of []string
		if c.Stack != "" {
			of = []string{"in " + c.Stack}
		}
		add(attentionItem{Sev: p.Sev, Title: c.Name, Kind: p.Words, Reason: p.Status, Since: p.Since,
			Href: place.Href(c), Action: "Open", Other: place.other(at)}, of...)
	}
	for _, at := range stackOrder {
		sp := byStack[at]
		_, name, _ := strings.Cut(at, "/")
		if len(sp.problems) == 0 {
			continue
		}
		slices.SortStableFunc(sp.problems, func(a, b containerProblem) int { return severityRank(a.Sev) - severityRank(b.Sev) })
		var each []string
		for i, p := range sp.problems {
			if i == reasonLimit {
				each = append(each, fmt.Sprintf("%d more", len(sp.problems)-i))
				break
			}
			each = append(each, p.Name+": "+p.Status)
		}
		shown := deploys.ServiceContainers(name, sp.containers)
		reason := strings.Join(each, ". ") + fmt.Sprintf(". %d of %d running.", sp.running, len(shown))
		_, said := pipsOf(name, shown, false, nil)
		_, kind := verdict(said)
		// Since when is said only of the container the words name.
		ended := ""
		for _, c := range shown {
			if _, level, _ := containerSays(c); level != "" && strings.HasPrefix(kind, deploys.ServiceOf(c, name)+" ") {
				ended = since(c)
				break
			}
		}
		add(attentionItem{Sev: sp.problems[0].Sev, Title: title(at), Kind: kind, Reason: reason, Since: ended,
			Href: stackHref(at), Action: "Open"})
	}
	return items
}

// interruptedAttention is an item for each stack with containers an update set
// aside, unless Brine's own request on it is still running: that is the update
// at work. latest is each stack's newest deploy record.
func interruptedAttention(in attentionInput, latest map[string]stackDeploy) []attentionItem {
	var items []attentionItem
	for _, s := range in.Stacks {
		containers, host, at := in.Containers, "", in.Now
		if s.Host != "" {
			read := in.HostContainers[s.Host]
			if read.State != fleet.Known {
				continue // the host's own item says its containers are not known
			}
			containers, at = read.Containers, read.At
			for _, h := range in.Hosts {
				if h.ID == s.Host {
					host = h.Name + " · "
				}
			}
		}
		aside := 0
		for _, c := range containers {
			if c.Stack == s.Name && engine.SetAside(c) {
				aside++
			}
		}
		if aside == 0 {
			continue
		}
		reason := "Containers it replaced are still set aside. Recover the previous or the current containers."
		ref := in.at(s.Host, s.Name)
		if d, ok := latest[ref]; ok {
			switch r := d.Record; {
			case (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning) && !r.Fenced && in.Now.Sub(d.Record.Sent()) <= in.PendingAfter:
				continue
			case r.Unresolved():
				reason = "Containers it replaced are still set aside. Acknowledge the interrupted request, then recover."
			}
		}
		items = append(items, attentionItem{Sev: attentionErr, Title: in.title(ref), Kind: capitalize(deploys.ClassWord("aside")), Reason: reason,
			Meta: fmt.Sprintf("%s%d set aside", host, aside), Href: stackHref(ref), Action: "Recover", At: at, AtLabel: "read"})
	}
	return items
}

// stackNoted is what the host of one stack last said is unknown.
type stackNoted struct {
	Stack, HostName, Host string
	Born                  time.Time
	Noted                 hostdeploy.Noted
}

// unknownDataAttention is an item for each service a restore left with unknown
// data, by the records or by what the host said: the service is down until
// someone chooses a way on.
func unknownDataAttention(deploys []stackDeploy, noted []stackNoted, title func(at string) string) []attentionItem {
	records := map[string][]*hostdeploy.Record{}
	hostNames := map[string]string{}
	for _, d := range deploys {
		records[d.Stack] = append(records[d.Stack], d.Record)
		hostNames[d.Stack] = d.HostName
	}
	unknown := map[string][]hostdeploy.Unknown{}
	for stack, list := range records {
		unknown[stack] = hostdeploy.DataUnknown(list, list[0].Host)
	}
	for _, n := range noted {
		unknown[n.Stack] = n.Noted.With(unknown[n.Stack], records[n.Stack], n.Host, n.Born)
		hostNames[n.Stack] = n.HostName
	}
	var items []attentionItem
	for stack, list := range unknown {
		for _, u := range list {
			cause, at := unknownCause(u), unknownSince(records[stack], u)
			if u.FromHost {
				cause = "The host says a restore left its data unknown, and Brine has no record of that restore."
			}
			if u.MayBeWriting {
				cause += " The restore command may still be writing."
			}
			items = append(items, attentionItem{Sev: attentionErr, Title: title(stack), Kind: "Data unknown: " + u.Service + " is down",
				Reason: cause + " Open the stack to choose a way on.",
				Meta:   hostNames[stack], Href: stackHref(stack), Action: "Open", At: at, AtLabel: "restore"})
		}
	}
	return items
}

// stuckRemovalAttention is an item for each expired snapshot whose removal
// failed or has no known end. The deploy it ran with is not failed by it, so
// nothing else would say so.
func stuckRemovalAttention(deploys []stackDeploy, title func(at string) string) []attentionItem {
	records := map[string][]*hostdeploy.Record{}
	hostNames := map[string]string{}
	for _, d := range deploys {
		records[d.Stack] = append(records[d.Stack], d.Record)
		hostNames[d.Stack] = d.HostName
	}
	var items []attentionItem
	for _, stack := range slices.Sorted(maps.Keys(records)) {
		for _, x := range hostdeploy.StuckRemovals(records[stack], records[stack][0].Host) {
			item := attentionItem{Sev: attentionWarn, Title: title(stack), Kind: "Expired snapshot of " + x.Service + " not deleted",
				Reason: "Deleting snapshot " + x.ID + " failed, and it can no longer be restored. A later deploy that deletes expired snapshots tries again.",
				Meta:   hostNames[stack], Href: stackHref(stack) + "?tab=history", Action: "Open", At: x.At, AtLabel: "deploy"}
			if x.State == "remove_unknown" {
				item.Sev, item.Kind = attentionUnknown, "Snapshot removal of "+x.Service+" unknown"
				item.Reason = "Whether snapshot " + x.ID + " was deleted is unknown, and its remove command may still be running. The next deploy that saves, restores or removes for " + x.Service + " first stops what is left of it."
			}
			items = append(items, item)
		}
	}
	return items
}

func unknownCause(u hostdeploy.Unknown) string {
	if u.RequestID == "" {
		return "A restore left its data unknown."
	}
	return fmt.Sprintf("Restore request %.8s did not finish, so its data is unknown.", u.RequestID)
}

func unknownSince(records []*hostdeploy.Record, u hostdeploy.Unknown) time.Time {
	for _, r := range records {
		if r.RequestID == u.RequestID {
			return r.CreatedAt
		}
	}
	return time.Time{}
}

// healthNote appends the reported health when Status does not carry it, as
// Podman's does not: "Up 42 seconds" alone reads as fine for an unhealthy
// container. Docker's Status already ends with it.
func healthNote(c engine.ContainerInfo) string {
	if c.HealthStatus == nil || *c.HealthStatus == "" {
		return ""
	}
	note := " (" + *c.HealthStatus + ")"
	if *c.HealthStatus == "starting" {
		note = " (health: starting)"
	}
	if strings.HasSuffix(c.Status, strings.TrimPrefix(note, " ")) {
		return ""
	}
	return note
}

// restartNote appends the engine's restart count when it was read and is above
// zero. An unknown or zero count says nothing.
func restartNote(c engine.ContainerInfo) string {
	if c.RestartCount == nil || *c.RestartCount == 0 {
		return ""
	}
	if *c.RestartCount == 1 {
		return " · restarted 1 time"
	}
	return fmt.Sprintf(" · restarted %d times", *c.RestartCount)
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
	in := attentionInput{Now: time.Now().UTC(), PendingAfter: 15 * time.Minute}
	in.PendingAfter = h.Deploys.PendingAfter()
	in.Names, in.Labels = namer(h.hostNamer()), map[string]string{}
	for _, st := range inv.stacks {
		in.Labels[h.at(st)] = h.label(st)
	}
	in.Drafts = h.accounts.draftAttention(r, in.Now)
	snap.Stacks, in.Unreadable = inv.stacks, inv.unreadable
	in.StacksUnavailable = inv.err != nil
	in.Waiting = h.deploys.waitingPlans(snap.Stacks, in.Now)
	for _, st := range snap.Stacks {
		if item, ok := h.moves.moveAttention(st, in.Now); ok {
			in.Moves = append(in.Moves, item)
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
	if in.ContainersUnavailable = err != nil && (live == nil || !live.reading); in.ContainersUnavailable {
		in.Local, in.Machine = local, h.machineName(r.Context())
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
	if in.StacksUnavailable {
		snap.Stacks = nil
	}
	in.Stacks, in.Containers = snap.Stacks, snap.Containers
	in.AutoFailed = map[string]autoStatus{}
	for _, s := range in.Stacks {
		if st := h.stacks.autoStatusOf(s); st != nil && (st.State == "failed" || st.State == "refused" || st.State == "unknown") && (s.Git == nil || s.Git.SyncError == "") {
			in.AutoFailed[h.at(s)] = *st
		}
	}
	if h.fleetOn(r) {
		in.Hosts = h.fleet.dir.List()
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
		in.Machine, in.Disks = h.machineName(r.Context()), map[string]*fullDisk{}
		for _, id := range append([]string{hostdeploy.LocalHost}, slices.Collect(maps.Keys(in.HostContainers))...) {
			in.Disks[id] = h.hosts.diskOf(r.Context(), id)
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
			if !in.StacksUnavailable {
				in.Deploys, in.DeploysUnavailable = h.readDeploys(snap.Stacks)
				in.Changed = h.stacks.changedStacks(snap.Stacks)
				noted, unreadable := h.readNoted(snap.Stacks)
				in.Noted, in.DeploysUnavailable = noted, in.DeploysUnavailable || unreadable
			}
			if h.hooks() != nil && auth.IsAccount(r) {
				in.Triggers, err = h.hooks().Triggers(r.Context())
				in.TriggersUnavailable = err != nil
				in.StackBackupsUnavailable = err != nil && !in.StacksUnavailable
				if err == nil {
					in.StackBackups, in.StackBackupsUnavailable = h.backups.readStackBackups(r.Context(), snap.Stacks, in.Triggers)
				}
				in.Automation = h.hooks().Health()
				in.Alerts, err = h.hooks().AlertDestinations(r.Context())
				in.AlertsUnavailable = err != nil
				in.AlertsLost = h.hooks().AlertsLost()
				in.Observing = true
			}
		}
	}
	in.SwitchesDamaged = auth.IsOwner(r) && h.Switches.Damaged() != nil
	if h.backup() != nil {
		in.BackupInterval = h.backup().Settings().Interval
		in.Backups, err = h.backup().History()
		in.BackupsUnavailable = err != nil
		if err != nil {
			in.Backups = nil
		}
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
		if err != nil {
			in.HooksUnavailable = true
		} else {
			names := map[string]string{}
			for _, ep := range endpoints {
				names[ep.ID] = ep.Name
			}
			for _, d := range deliveries {
				name, ok := names[d.EndpointID]
				if !ok {
					continue
				}
				in.Hooks = append(in.Hooks, hookOutcome{Endpoint: name, Status: string(d.Status), Attempts: d.Attempts, HTTPStatus: d.HTTPStatus, ErrorCategory: d.ErrorCategory, At: d.UpdatedAt})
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

// triggerAttention is an item for each incoming trigger past its end date.
func triggerAttention(in attentionInput) []attentionItem {
	const href = "/settings/webhooks#incoming"
	var items []attentionItem
	if in.Automation.Incoming == "failing" {
		items = append(items, attentionItem{Sev: attentionErr, Title: "Schedules and triggers", Kind: "Storage error", Reason: "Brine cannot save or read their records. It keeps trying; check disk space on Brine's machine.", Href: href, Action: "Open", At: in.Now})
	}
	if in.Automation.Delivery == "failing" {
		items = append(items, attentionItem{Sev: attentionWarn, Title: "Webhook delivery", Kind: "Storage error", Reason: "Brine cannot save or read its records. It keeps trying; check disk space on Brine's machine.", Href: "/settings/webhooks", Action: "Open", At: in.Now})
	}
	if in.TriggersUnavailable {
		return append(items, attentionItem{Sev: attentionUnknown, Title: "Incoming triggers", Kind: "Unavailable", Reason: "Triggers could not be read, so none can be assumed to run.", Href: href, Action: "Open", At: in.Now})
	}
	for _, t := range in.Triggers {
		if t.Expired(in.Now) {
			items = append(items, attentionItem{Sev: attentionWarn, Title: t.Name, Kind: "Trigger expired", Reason: "It starts nothing until its end date is changed or removed.", Href: href, Action: "Open", At: t.ExpiresAt, AtLabel: "ended"})
		}
	}
	return items
}

// backupAttention reports a scheduled run that failed and has not been followed by a
// success, a schedule whose newest success is older than twice its interval, and an
// unreadable history. Manual-only installs are never "overdue".
func backupAttention(in attentionInput) []attentionItem {
	const href = "/settings/backup"
	if in.BackupsUnavailable {
		return []attentionItem{{Sev: attentionUnknown, Title: "Backup history", Kind: "Unavailable", Reason: "Recorded backups could not be read, so none can be assumed fine.", Href: href, Action: "Open", At: in.Now}}
	}
	var items []attentionItem
	var newestSched, newestOK *backup.Record
	for i := range in.Backups {
		rec := &in.Backups[i]
		if rec.Trigger == "schedule" && (newestSched == nil || rec.At.After(newestSched.At)) {
			newestSched = rec
		}
		if rec.Result == backup.Succeeded && (newestOK == nil || rec.At.After(newestOK.At)) {
			newestOK = rec
		}
	}
	// Alert while the newest scheduled run failed and no success (of any trigger) is
	// newer than it. A later manual failure does not clear it.
	if newestSched != nil && newestSched.Result != backup.Succeeded && (newestOK == nil || !newestOK.At.After(newestSched.At)) {
		reason := newestSched.Reason
		if reason == "" {
			reason = "No reason was recorded."
		}
		items = append(items, attentionItem{Sev: attentionErr, Title: "Scheduled backup", Kind: "Backup failed", Reason: reason, Href: href, Action: "Open", At: newestSched.At})
	}
	if in.BackupInterval > 0 && newestOK != nil && in.Now.Sub(newestOK.At) > 2*in.BackupInterval {
		items = append(items, attentionItem{Sev: attentionWarn, Title: "Backups", Kind: "Backup overdue",
			Reason: "The newest successful snapshot is older than twice the schedule interval.", Meta: scheduleLabel(in.BackupInterval),
			Href: href, Action: "Open", At: newestOK.At, AtLabel: "last success"})
	}
	return items
}

// stackBackupAttention is an item for each scheduled backup job whose last run
// did not succeed, is unknown, or is too old.
func stackBackupAttention(in attentionInput) []attentionItem {
	var items []attentionItem
	if in.StackBackupsUnavailable {
		items = append(items, attentionItem{Sev: attentionUnknown, Title: "Stack backups", Kind: "Unavailable", Reason: "Backup schedules and their runs could not be read, so none can be assumed fine.", Href: "/stacks", Action: "Open", At: in.Now})
	}
	for _, b := range in.StackBackups {
		if sev, kind, why, at, ok := stackBackupConcern(b, in.Now); ok {
			meta := "Job " + b.Schedule.Job
			if b.Schedule.SavesData() {
				meta = "Stack data"
			}
			items = append(items, attentionItem{Sev: sev, Title: in.title(b.Stack), Kind: kind, Reason: why, Meta: meta, Href: stackHref(b.Stack) + "?tab=backups", Action: "Open", At: at})
		}
	}
	return items
}

// readDeploys reads the sent deploy records of the host that deploys each stack.
// One unreadable stack makes the whole set unavailable rather than partial.
func (h *homePages) readDeploys(stacks []*store.Stack) ([]stackDeploy, bool) {
	var out []stackDeploy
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
				out = append(out, stackDeploy{Stack: h.at(st), HostName: name, Record: rec})
			}
		}
	}
	return out, false
}

// readNoted reads what each stack's host last said is unknown. It reports a
// stack whose note cannot be read, as an unreadable record is.
func (h *homePages) readNoted(stacks []*store.Stack) ([]stackNoted, bool) {
	var out []stackNoted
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
			out = append(out, stackNoted{Stack: h.at(st), HostName: hostName(host), Host: host, Born: st.CreatedAt, Noted: noted})
		}
	}
	return out, false
}
