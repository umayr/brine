package web

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// homePages are the dashboard, Attention, and the command palette.
type homePages struct{ *Handler }

func (h *homePages) routes(r router) {
	r.short.Get("/", h.dashboard)
	r.short.Get("/web/dashboard", h.dashboardBody)
	r.short.Get("/attention", h.attentionPage)
	r.short.Get("/web/attention/count", h.attentionCount)
	r.short.Get("/web/attention/hosts", h.attentionHosts)
	r.short.Get("/web/palette", h.palette)
}

// What the Dashboard and the Stacks page draw: the stacks as a list or a table,
// from stackRows, and the sentence that heads the Dashboard.

const (
	viewList  = "list"
	viewTable = "table"
)

// viewCookie names the browser's choice of list or table for one page. It is a
// cookie so that the first paint already is the chosen view.
func viewCookie(page string) string { return "brine-view-" + page }

// viewOf is the view of a page, or its default when the browser chose none.
func viewOf(r *http.Request, page string) string {
	if c, err := r.Cookie(viewCookie(page)); err == nil && (c.Value == viewList || c.Value == viewTable) {
		return c.Value
	}
	if page == "stacks" {
		return viewTable
	}
	return viewList
}

// stackItem is one stack of a list or a table. A value Brine did not read is
// marked as not known, never left looking empty.
type stackItem struct {
	Name, Href       string
	HostID, HostName string
	Level, Words     string
	More             int
	// Sentence is the mark's, and Tip the row's.
	Sentence, Tip string
	Pips          pipsView
	Update        bool

	Address      stackAddress
	Version      string
	Deployed     *lastDeploy
	AddressKnown bool
	VersionKnown bool
	DeployKnown  bool
	// NotDeployed leaves the address, version and deploy cells empty.
	NotDeployed bool
	// Stale is set when the values are the last a silent host reported.
	Stale      bool
	Reading    bool
	Unreadable bool
	// Moving says that the stack is being moved to another host.
	Moving bool

	// Tags are the chips the row answers, and Filter the text the filter reads.
	Tags, Filter string
	// InGroups names the stack's groups.
	InGroups string
	Rank     int
}

// DeployedUnix sorts the Deployed column; never is oldest.
func (i stackItem) DeployedUnix() int64 {
	if i.Deployed == nil {
		return 0
	}
	return i.Deployed.At.Unix()
}

// AddressText is what the Address column shows and sorts by.
func (i stackItem) AddressText() string { return cmp.Or(i.Address.Text, i.Address.Port) }

type stackGroup struct {
	ID, Name string
	// Key tells the rows of a stack that is under two heads apart.
	Key   string
	Here  bool
	Items []stackItem
}

// stacksView is the stacks of one page as the list and the table draw them.
type stacksView struct {
	View string
	// Items are ordered worst first, then by name: the table's order.
	Items []stackItem
	// Groups are the list's, one for each host shown.
	Groups []stackGroup
	// TableGroups are the table's: all of Items, or the groups when Gathered.
	TableGroups []stackGroup
	Gathered    bool
	// Multi is set with more than one host shown: the list then has a head per
	// host and the table a Host column.
	Multi bool
	// Reading is set when a stack's host has not answered yet.
	Reading bool
	may
}

// Count is how many stacks answer a chip.
func (v stacksView) Count(tag string) int {
	n := 0
	for _, i := range v.Items {
		if slices.Contains(strings.Fields(i.Tags), tag) {
			n++
		}
	}
	return n
}

func stackSentence(row stackRow) string {
	switch {
	case row.Level == levelReading:
		return "Reading"
	case row.Level == levelUnknown && !row.ReadAt.IsZero():
		return "Last reported; its host does not answer"
	case row.Words == "":
		return "Running"
	case row.More > 0:
		return capitalize(row.Words) + " and " + strconv.Itoa(row.More) + " more"
	}
	return capitalize(row.Words)
}

func itemOf(row stackRow) stackItem {
	i := stackItem{
		Name: row.Name, Href: stackHref(row.Name), HostID: row.HostID, HostName: row.HostName,
		Level: row.Level, Words: row.Words, More: row.More, Sentence: stackSentence(row),
		Address: row.Address, Version: row.Version, Deployed: row.Deployed, Update: row.Updates > 0,
		Stale: !row.Available && !row.ReadAt.IsZero(), Rank: levelRank[row.Level], Reading: row.Reading,
	}
	i.NotDeployed, i.Moving = row.NotDeployed, row.Moving
	read := row.Available || i.Stale
	i.AddressKnown = read
	i.VersionKnown = read && row.Version != ""
	i.DeployKnown = row.Recorded
	list := make([]pip, len(row.Pips))
	running, stopped, crashed := 0, 0, 0
	for n, p := range row.Pips {
		list[n] = pip{State: p.State, Name: p.Name}
		switch p.State {
		case "run":
			running++
		case "stop":
			stopped++
		case "err":
			crashed++
		}
	}
	i.Pips = pips(list)

	var tags []string
	switch row.Level {
	case levelWrong, levelUnknown:
		tags = append(tags, "attention")
	case levelWaiting:
		tags = append(tags, "waiting")
	}
	if row.Available && crashed == 0 && (stopped > 0 || len(row.Pips) == 0) {
		tags = append(tags, "stopped")
	}
	i.Tags = strings.Join(tags, " ")
	source := "workspace"
	if row.Git != nil {
		source = "git " + row.Git.Branch
	}
	i.Filter = strings.Join([]string{row.Name, row.HostName, source, row.Address.Text}, " ")

	var tip []string
	if i.Pips.Label != "" {
		tip = append(tip, i.Pips.Label+".")
	} else {
		tip = append(tip, i.Sentence+".")
	}
	var facts []string
	if i.VersionKnown {
		facts = append(facts, "version "+row.Version)
	}
	switch {
	case i.Deployed != nil && i.Deployed.Who != "":
		facts = append(facts, "deployed "+ago(i.Deployed.At)+" by "+i.Deployed.Who)
	case i.Deployed != nil:
		facts = append(facts, "deployed "+ago(i.Deployed.At))
	case i.DeployKnown && !i.NotDeployed:
		facts = append(facts, "never deployed")
	}
	if len(facts) > 0 {
		tip = append(tip, capitalize(strings.Join(facts, ", "))+".")
	}
	if row.Undeployed {
		tip = append(tip, "Its saved source differs from the last deploy.")
	}
	switch s := row.AutoStatus; {
	case autoPaused(row):
		tip = append(tip, "Saved preference only; background auto-deploy is paused.")
	case !row.AutoDeploys:
	case s == nil:
		tip = append(tip, "Auto-deploy is on.")
	default:
		text := "Last auto-deploy: " + cmp.Or(s.Commit, "revision unknown") + " " + s.Label()
		if s.Reason != "" {
			text += " (" + s.Reason + ")"
		}
		tip = append(tip, text+", "+s.At.UTC().Format("2006-01-02 15:04:05 UTC")+".")
	}
	i.Tip = strings.Join(tip, " ")
	return i
}

func ago(at time.Time) string {
	if d := time.Since(at); d >= time.Minute {
		return shortAge(d) + " ago"
	}
	return "just now"
}

func unreadableItem(name string) stackItem {
	return stackItem{
		Name: name, Href: stackHref(name), Level: levelUnknown, Words: "unreadable", Sentence: "Stack data unreadable",
		Tip: "Stack data unreadable. Nothing about it is known.", Unreadable: true, Rank: levelRank[levelUnknown],
		Tags: "attention", Filter: name + " unreadable",
	}
}

// buildStacks arranges the rows for a page. groups name the hosts in view, in
// order; one with no stacks is left out.
func buildStacks(rows []stackRow, unreadable []store.UnreadableStack, groups []stackGroup, view string, role may) (v stacksView) {
	v = stacksView{View: view, may: role}
	defer func() { v.TableGroups = []stackGroup{{Items: v.Items}} }()
	for _, s := range unreadable {
		v.Items = append(v.Items, unreadableItem(s.Name))
	}
	for _, row := range rows {
		v.Items = append(v.Items, itemOf(row))
		v.Reading = v.Reading || row.Reading
	}
	slices.SortStableFunc(v.Items, func(a, b stackItem) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), strings.Compare(a.Name, b.Name), strings.Compare(a.HostName, b.HostName))
	})
	if len(v.Items) == 0 {
		return v
	}
	byName := slices.Clone(v.Items)
	slices.SortStableFunc(byName, func(a, b stackItem) int { return strings.Compare(a.Name, b.Name) })
	seen := map[string]bool{}
	for _, g := range groups {
		seen[g.ID] = true
		for _, i := range byName {
			if i.HostID == g.ID {
				g.Items = append(g.Items, i)
			}
		}
		if len(g.Items) > 0 {
			v.Groups = append(v.Groups, g)
		}
	}
	// Stacks of a removed host, and those nothing is known of, are not dropped.
	rest := map[string][]stackItem{}
	var order []string
	for _, i := range byName {
		if seen[i.HostID] {
			continue
		}
		name := cmp.Or(i.HostName, "not readable")
		if rest[name] == nil {
			order = append(order, name)
		}
		rest[name] = append(rest[name], i)
	}
	for _, name := range order {
		v.Groups = append(v.Groups, stackGroup{Name: name, Items: rest[name]})
	}
	v.Multi = max(len(groups), len(v.Groups)) > 1
	return v
}

// ---------------------------------------------------------------- headline

type headline struct {
	Text, Behind string
}

// subject is one thing the headline counts.
type subject struct{ name, on string }

func countSubjects(list []subject) string {
	if len(list) == 1 {
		if list[0].on != "" {
			return list[0].name + " on " + list[0].on + " needs you."
		}
		return list[0].name + " needs you."
	}
	return strconv.Itoa(len(list)) + " things need you."
}

// headlineInput is what the headline is made of.
type headlineInput struct {
	StacksUnavailable, ContainersUnavailable bool
	// NotRead names hosts whose containers are not known.
	NotRead string
	// Reading names hosts that have not answered yet.
	Reading []string
	Items   []stackItem
	Needs   []subject
	Waits   int
	Running []string
}

// headlineText says fine only when everything was read and nothing is wrong,
// unknown or stale.
func headlineText(in headlineInput) string {
	var text string
	unknown := in.NotRead != "" || slices.ContainsFunc(in.Items, func(i stackItem) bool { return i.Level == levelUnknown || i.Stale })
	switch {
	case in.StacksUnavailable:
		return "Stacks could not be read."
	case in.ContainersUnavailable:
		return "Containers could not be read."
	case len(in.Needs) > 0:
		text = countSubjects(in.Needs)
	case len(in.Reading) == 1:
		text = "Still reading " + in.Reading[0] + "."
	case len(in.Reading) > 1:
		text = fmt.Sprintf("Still reading %d hosts.", len(in.Reading))
	case unknown:
		text = "Not everything is known."
	case len(in.Items) == 0:
		return "No stacks yet."
	case len(in.Running) > 0:
		text = "Deploying " + in.Running[0] + "."
	default:
		stopped := 0
		for _, i := range in.Items {
			if i.Level == levelOff {
				stopped++
			}
		}
		switch fine := len(in.Items) - stopped; {
		case fine == 0 && stopped == 1:
			text = in.Items[0].Name + " is stopped."
		case fine == 0:
			text = fmt.Sprintf("All %d stacks are stopped.", stopped)
		case stopped > 0:
			text = fmt.Sprintf("%d %s fine, %d stopped.", fine, map[bool]string{true: "is", false: "are"}[fine == 1], stopped)
		case fine == 1:
			text = in.Items[0].Name + " is fine."
		case in.Waits > 0:
			text = fmt.Sprintf("Nothing is broken in %d stacks.", fine)
		default:
			text = fmt.Sprintf("All %d stacks are fine.", fine)
		}
	}
	switch {
	case in.Waits == 1:
		text += " 1 waits."
	case in.Waits > 1:
		text += fmt.Sprintf(" %d wait.", in.Waits)
	}
	return text
}

// containerCount is the counts behind the headline.
type containerCount struct {
	running, total, stale, health, others int
	// uncounted are hosts whose containers were not read.
	uncounted int
}

func (c *containerCount) add(list []engine.ContainerInfo, stale bool) {
	for _, x := range list {
		if stale {
			c.stale++
			continue
		}
		c.total++
		if x.State == "running" {
			c.running++
			if x.HealthStatus != nil {
				c.health++
			}
		}
		if x.Stack == "" && x.Labels["dill.job-stack"] == "" && x.Labels["dill.stack"] == "" {
			c.others++
		}
	}
}

// ---------------------------------------------------------------- the Dashboard

type dashboardView struct {
	Headline headline
	Alerts   []dashAlert
	// MoreAlerts counts the queue's items that are on the Needs attention page
	// alone.
	MoreAlerts int
	// OtherAlerts are the containers with a problem that are in no stack of
	// Brine's, and MoreOthers those on the Needs attention page alone.
	OtherAlerts []attentionItem
	MoreOthers  int
	Hosts       []hostRow
	Stacks      stacksView
	Others      int
	// History is whether metrics history is on, for the sparklines.
	History bool
	// Unread is set when the stacks could not be read, which is not the same as
	// there being none.
	Unread bool
	// Reading is set when a host has not answered yet: the page asks again.
	Reading bool
	may
}

type dashAlert struct {
	Level, Subject, Href, On, Text, Why, AtLabel, Sev string
	Since                                             string
	At                                                time.Time
	Actions                                           []alertAction
}

func alertOf(i attentionItem) dashAlert {
	return dashAlert{Level: i.Level(), Subject: i.Title, Href: i.Href, On: i.Meta, Text: i.Kind, Why: i.Reason, AtLabel: i.AtLabel, Sev: i.Sev, Since: i.Since, At: i.At, Actions: i.Actions()}
}

var alertRank = map[string]int{levelWrong: 0, levelUnknown: 1, levelWaiting: 2}

// dashboardNews joins the attention queue with what only a stack's row says,
// such as a waiting image update, so that everything the headline counts has an
// alert.
func dashboardNews(items []attentionItem, rows []stackRow, multi bool, role may) (alerts []dashAlert, more int, needs []subject, waits int) {
	named := map[string]bool{}
	hostItem := map[string]bool{}
	needed, waiting := map[string]bool{}, map[string]bool{}
	on := map[string]string{}
	for _, row := range rows {
		if multi {
			on[row.Name] = row.HostName
		}
	}
	for n, item := range items {
		named[item.Title] = true
		// An inventory that was not read is said by the headline itself.
		unread := item.Kind == kindUnavailable
		if id, ok := strings.CutPrefix(item.Href, hostsPath+"/"); ok && !strings.Contains(id, "/") {
			hostItem[id] = true
		}
		switch item.Level() {
		case levelWaiting:
			waiting[item.Title] = true
		default:
			if !unread && !needed[item.Title] {
				needed[item.Title] = true
				needs = append(needs, subject{item.Title, on[item.Title]})
			}
		}
		if n < attentionPanelLimit {
			alerts = append(alerts, alertOf(item))
		}
	}
	more = max(len(items)-attentionPanelLimit, 0)
	for _, row := range rows {
		if row.Level == levelOK || row.Level == levelOff || row.Level == levelReading || named[row.Name] {
			continue
		}
		// A silent host's own item speaks for its stacks.
		if row.Level == levelUnknown && hostItem[row.HostID] {
			continue
		}
		action := "Open"
		if role.CanRun() && row.Updates > 0 {
			action = "Review"
		}
		alert := dashAlert{Level: row.Level, Subject: row.Name, Href: stackHref(row.Name), Text: row.Words,
			Actions: []alertAction{{Label: action, Href: stackHref(row.Name), Aria: action + ": " + row.Name}}}
		if multi {
			alert.On = "on " + row.HostName
		}
		alerts = append(alerts, alert)
		if row.Level == levelWaiting {
			waiting[row.Name] = true
		} else {
			needed[row.Name] = true
			needs = append(needs, subject{row.Name, on[row.Name]})
		}
	}
	slices.SortStableFunc(alerts, func(a, b dashAlert) int { return alertRank[a.Level] - alertRank[b.Level] })
	for name := range waiting {
		if !needed[name] {
			waits++
		}
	}
	return alerts, more, needs, waits
}

func (h *homePages) dashboardRead(r *http.Request, scope hostScope) dashboardView {
	ctx := r.Context()
	role := mayOf(r)
	// The hosts are asked first, together with the reads other pages share, so
	// that the queue has their containers. A host with stacks is read as the
	// Stacks page reads it; one without is only counted, so a recent read does.
	ages := map[string]time.Duration{}
	if h.fleetOn(r) {
		bound := map[string]bool{}
		all, _ := h.Stacks.List()
		for _, s := range all {
			bound[s.Host] = true
		}
		for _, host := range h.fleet.dir.List() {
			if !scope.Covers(host.ID) {
				continue
			}
			ages[host.ID] = attentionReread
			if bound[host.ID] {
				ages[host.ID] = 0
			}
		}
	}
	wait, stop := liveContext(r)
	defer stop()
	live := h.stacks.readLive(wait, ages)
	r = withLive(r, live)

	var count containerCount
	var reading []string
	names := h.hostNames(ctx)
	for id, on := range live.hosts {
		if id == hostdeploy.LocalHost {
			continue
		}
		if on.reading {
			reading = append(reading, id)
			continue
		}
		if on.known {
			for _, list := range on.by {
				count.add(list, false)
			}
			continue
		}
		count.uncounted++
		for _, list := range on.stale {
			count.add(list, true)
		}
	}
	snap := h.readAttention(r, reading...)
	in := snap.Input
	stacks := slices.DeleteFunc(slices.Clone(snap.Stacks), func(s *store.Stack) bool { return !scope.Covers(cmp.Or(s.Host, hostdeploy.LocalHost)) })
	rows, _ := h.stacks.stackRows(r, stacks, live.hosts)
	groups := h.groups.groupsInView(r, scope)
	v := dashboardView{may: role, Unread: in.StacksUnavailable, History: h.History != nil, Hosts: h.hosts.hostRowViews(r, scope, h.liveAllowed(r), snap.Stacks, in.StacksUnavailable)}
	localReading := live.reading && scope.Covers(hostdeploy.LocalHost)
	var readingNames []string
	if localReading {
		readingNames = append(readingNames, names[hostdeploy.LocalHost])
	}
	for _, id := range reading {
		readingNames = append(readingNames, names[id])
	}
	slices.Sort(readingNames)
	v.Reading = len(readingNames) > 0
	// A host that has not answered is neither fine nor a problem, and Brine's
	// own does not look fine when its containers were not read.
	for i := range v.Hosts {
		if v.Hosts[i].Local && localReading || slices.Contains(reading, v.Hosts[i].ID) {
			v.Hosts[i].setReading()
			continue
		}
		if v.Hosts[i].Local && in.ContainersUnavailable && v.Hosts[i].Kind == levelOK {
			v.Hosts[i].setNotRead()
		}
	}
	v.Stacks = buildStacks(rows, in.Unreadable, groups, viewOf(r, "dashboard"), role)
	for _, name := range readingNames {
		snap.NotRead = slices.DeleteFunc(snap.NotRead, func(n string) bool { return n == name })
	}
	queue := h.scopedQueue(snap, scope)
	var needs []subject
	var waits int
	v.Alerts, v.MoreAlerts, needs, waits = dashboardNews(queue.Items, rows, v.Stacks.Multi, role)
	v.OtherAlerts = queue.Others[:min(len(queue.Others), attentionPanelLimit)]
	v.MoreOthers = len(queue.Others) - len(v.OtherAlerts)

	if scope.Covers(hostdeploy.LocalHost) && !in.ContainersUnavailable {
		count.add(snap.Containers, false)
	}
	v.Others = count.others

	input := headlineInput{StacksUnavailable: in.StacksUnavailable, ContainersUnavailable: in.ContainersUnavailable && scope.Covers(hostdeploy.LocalHost),
		NotRead: queue.NotRead, Reading: readingNames, Items: v.Stacks.Items, Needs: needs, Waits: waits}
	for _, row := range rows {
		if row.Running != "" {
			input.Running = append(input.Running, row.Name)
		}
	}
	v.Headline = headline{Text: headlineText(input), Behind: behindText(input, v.Hosts, count)}
	return v
}

// behindText is the counts the headline opens into.
func behindText(in headlineInput, hostList []hostRow, c containerCount) string {
	var out []string
	if len(hostList) > 1 && len(in.Reading) == 0 {
		answer := 0
		for _, host := range hostList {
			if host.Answers {
				answer++
			}
		}
		if answer == len(hostList) {
			out = append(out, fmt.Sprintf("All %d hosts answer.", answer))
		} else {
			out = append(out, fmt.Sprintf("%d of %d hosts answer.", answer, len(hostList)))
		}
	}
	if in.ContainersUnavailable {
		out = append(out, "This machine's containers could not be read.")
	}
	if !in.ContainersUnavailable && len(in.Reading) == 0 || c.total > 0 {
		verb := "run"
		if c.total == 1 {
			verb = "runs"
		}
		out = append(out, fmt.Sprintf("%d of %s %s.", c.running, plural(c.total, "container", "containers"), verb))
	}
	if c.uncounted > 0 {
		out = append(out, "The containers of "+plural(c.uncounted, "host", "hosts")+" are not counted.")
	}
	if c.stale > 0 {
		out = append(out, fmt.Sprintf("%d are shown as last reported.", c.stale))
	}
	if c.running > 0 {
		out = append(out, fmt.Sprintf("Health is reported by %d of the %d that run.", c.health, c.running))
	}
	if len(in.Reading) > 0 {
		out = append(out, "The containers on "+strings.Join(in.Reading, ", ")+" are still being read.")
	}
	if in.NotRead != "" {
		out = append(out, "The containers on "+in.NotRead+" were not read.")
	}
	return strings.Join(out, " ")
}

type dashboardData struct{ pageData }

func (h *homePages) dashboard(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scoped(w, r); !ok {
		return
	}
	head := h.head(r, "dashboard")
	if head.CanOwn() && h.noStacks() {
		h.firstStart(w, r, head)
		return
	}
	h.render(w, "dashboard.html", &dashboardData{head})
}

// noStacks is whether Brine has no stack at all, and knows it.
func (h *homePages) noStacks() bool {
	stacks, err := h.Stacks.List()
	if err != nil || len(stacks) > 0 {
		return false
	}
	unreadable, err := h.Stacks.Unreadable()
	return err == nil && len(unreadable) == 0
}

// firstStart is New stack as the Dashboard of a Brine with no stacks, with what
// needs a person above it.
func (h *homePages) firstStart(w http.ResponseWriter, r *http.Request, head pageData) {
	d, r := h.stacks.newStack(r, head)
	d.First = true
	// Without an engine or a paired host no app could run.
	d.NoApps = d.Engine != nil && !h.fleetOn(r)
	var reading []string
	for id, on := range liveOf(r.Context()).hosts {
		if on.reading && id != hostdeploy.LocalHost {
			reading = append(reading, id)
		}
	}
	items := slices.DeleteFunc(h.readAttention(r, reading...).Items, func(i attentionItem) bool {
		return d.Engine != nil && i.Kind == kindUnavailable // said by Engine
	})
	d.Alerts, _, _, _ = dashboardNews(items, nil, false, d.may)
	h.render(w, "stacks/new.html", d)
}

// dashboardBody is the Dashboard's contents, which the page reads when it opens
// and again while it is visible.
func (h *homePages) dashboardBody(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	h.render(w, "dashboard-body", h.dashboardRead(r, scope))
}
