package web

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// homePages are the dashboard, Attention, and the command palette.
type homePages struct{ *Handler }

func (h *homePages) routes(r router) {
	r.short.Get("/", h.dashboard)
	r.short.Get("/web/dashboard", h.dashboardBody)
	r.short.Get("/web/usage", h.stacksUsage)
	r.short.Get("/attention", h.attentionPage)
	r.short.Get("/web/attention/count", h.attentionCount)
	r.short.Get("/web/attention/hosts", h.attentionHosts)
	r.short.Get(hiddenPath, h.stackHidden)
	r.short.Post(hiddenPath, h.changeHidden)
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
	Name, Href string
	// At is the stack's "host/name", and Key tells it in the list's element ids:
	// the name, with the host where another stack listed has it too. ShowHost is
	// the host written beside the name where no head says it.
	At, Key, ShowHost string
	HostID, HostName  string
	Level, Words      string
	// Told is set where a notice on the page already says the words.
	Told bool
	// Pips are drawn where not every container runs.
	Pips   pipsView
	Update bool

	Address     stackAddress
	Version     string
	Deployed    *lastDeploy
	DeployKnown bool
	// Stale is set when the values are the last a silent host reported.
	Stale      bool
	Reading    bool
	Unreadable bool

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
func (i stackItem) AddressText() string {
	return cmp.Or(i.Address.Text, i.Address.Port, i.Address.Several())
}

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
	// Usage gives each stack a place for its CPU and memory, which a wide
	// Dashboard fills.
	Usage bool
	may
}

// Columns is how many the table has.
func (v stacksView) Columns() int {
	n := 3
	if v.Multi {
		n++
	}
	if v.Usage {
		n += 2
	}
	return n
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

// Sentence is the row's state for a screen reader where the words beside the
// mark do not say it.
func (i stackItem) Sentence() string {
	switch {
	case i.Words == "":
		return "Running"
	case i.Told:
		return capitalize(i.Words)
	}
	return ""
}

func itemOf(row stackRow) stackItem {
	i := stackItem{
		Name: row.Name, Href: stackHref(row.At), At: row.At, HostID: row.HostID, HostName: row.HostName,
		Level: row.Level, Words: row.Words,
		Address: row.Address, Version: row.Version, Deployed: row.Deployed, DeployKnown: row.Recorded, Update: row.Updates > 0,
		Stale: !row.Available && !row.ReadAt.IsZero(), Rank: levelRank[row.Level], Reading: row.Reading,
	}
	if row.Level != levelOK {
		list := make([]pip, len(row.Pips))
		for n, p := range row.Pips {
			list[n] = pip{State: p.State, Says: p.Label}
		}
		i.Pips = pips(list)
	}

	var tags []string
	switch row.Level {
	case levelWrong, levelUnknown:
		tags = append(tags, "attention")
	case levelWaiting:
		tags = append(tags, "waiting")
	case levelOff:
		tags = append(tags, "stopped")
	}
	i.Tags = strings.Join(tags, " ")
	source := "workspace"
	if row.Git != nil {
		source = "git " + row.Git.Branch
	}
	words := append([]string{row.Name, row.HostName, source, cmp.Or(row.Address.Text, row.Address.Port)}, row.Search...)
	for _, app := range row.Address.Apps {
		words = append(words, app.Text)
	}
	i.Filter = strings.Join(words, " ")

	return i
}

// tell marks the rows whose words a notice on the page already says.
func (v *stacksView) tell(told map[string]bool) {
	for _, list := range append([][]stackItem{v.Items}, groupItems(v.Groups)...) {
		for i := range list {
			list[i].Told = told[list[i].At]
		}
	}
}

func groupItems(groups []stackGroup) (out [][]stackItem) {
	for _, g := range groups {
		out = append(out, g.Items)
	}
	return out
}

func unreadableItem(at string) stackItem {
	_, name, _ := strings.Cut(at, "/")
	return stackItem{
		Name: name, Href: stackHref(at), At: at, Level: levelUnknown, Words: "unreadable", Unreadable: true, Rank: levelRank[levelUnknown],
		Tags: "attention", Filter: name + " unreadable",
	}
}

// buildStacks arranges the rows for a page. groups name the hosts in view, in
// order; one with no stacks is left out.
// at is the "host/name" of a stack whose data cannot be read.
func buildStacks(rows []stackRow, unreadable []store.UnreadableStack, at func(host, name string) string, groups []stackGroup, view string, role may) (v stacksView) {
	v = stacksView{View: view, may: role}
	defer func() { v.TableGroups = []stackGroup{{Items: v.Items}} }()
	for _, s := range unreadable {
		host := s.Host
		// A stack that can be read has its address to itself. One whose host
		// nothing says is found under any other.
		if s.HostUnknown && slices.ContainsFunc(rows, func(r stackRow) bool { return r.Host == "" && r.Name == s.Name }) {
			host = "unknown"
		}
		v.Items = append(v.Items, unreadableItem(at(host, s.Name)))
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
	count := map[string]int{}
	for _, i := range v.Items {
		count[i.Name]++
	}
	for n, i := range v.Items {
		v.Items[n].Key = i.Name
		if count[i.Name] > 1 {
			v.Items[n].Key = strings.Replace(i.At, "/", "-", 1)
		}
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

// headlineInput is what the headline is made of. Each thing is counted once,
// under the worst that is true of it.
type headlineInput struct {
	StacksUnavailable, ContainersUnavailable bool
	// NotRead names hosts whose containers are not known.
	NotRead string
	// Reading names hosts that have not answered yet.
	Reading []string
	Items   []stackItem
	Needs   int
	Waits   int
	// Hidden counts what is hidden and wrong or not known.
	Hidden int
}

// headlineText is "All fine" only when everything was read and nothing is
// wrong, unknown or stale; else it says only what is not fine.
func headlineText(in headlineInput) string {
	switch {
	case in.StacksUnavailable:
		return "Stacks could not be read"
	case in.ContainersUnavailable:
		return "Containers could not be read"
	}
	var parts []string
	switch {
	case in.Needs == 1:
		parts = append(parts, "1 needs you")
	case in.Needs > 1:
		parts = append(parts, fmt.Sprintf("%d need you", in.Needs))
	}
	if in.Waits > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting", in.Waits))
	}
	var busy []stackItem
	off, stale := 0, 0
	for _, i := range in.Items {
		switch {
		case i.Level == levelRunning:
			busy = append(busy, i)
		case i.Level == levelOff:
			off++
		case i.Stale || i.Level == levelUnknown:
			stale++
		}
	}
	if len(busy) == 1 {
		parts = append(parts, busy[0].Name+" "+busy[0].Words)
	} else if len(busy) > 1 {
		parts = append(parts, fmt.Sprintf("%d changing", len(busy)))
	}
	if off > 0 {
		parts = append(parts, fmt.Sprintf("%d stopped", off))
	}
	switch {
	case len(in.Reading) == 1:
		parts = append(parts, "reading "+in.Reading[0])
	case len(in.Reading) > 1:
		parts = append(parts, fmt.Sprintf("reading %d hosts", len(in.Reading)))
	case in.NotRead != "":
		parts = append(parts, in.NotRead+" not read")
	case stale > 0 && in.Needs == 0:
		parts = append(parts, fmt.Sprintf("%d unknown", stale))
	}
	// Nothing reads as all fine while something that is wrong is hidden.
	if in.Hidden > 0 && in.Needs == 0 {
		parts = append(parts, fmt.Sprintf("%d hidden", in.Hidden))
	}
	switch {
	case len(parts) > 0 && strings.HasPrefix(parts[0], "reading "):
		return capitalize(strings.Join(parts, ", "))
	case len(parts) > 0:
		return strings.Join(parts, ", ")
	case len(in.Items) == 0:
		return "No stacks yet"
	}
	return "All fine"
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
	// Hidden counts the messages that are hidden.
	Hidden int
	Hosts  hostList
	Stacks stacksView
	Others int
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
	Stacks                                            []attentionStack
	Hide                                              *hideMenu
}

func alertOf(i attentionItem) dashAlert {
	return dashAlert{Level: i.Level(), Subject: i.Title, Href: i.Href, On: i.On(), Text: i.Kind, Why: i.Reason, AtLabel: i.AtLabel, Sev: i.Sev, Since: i.Since, At: i.At, Actions: i.Actions(), Stacks: i.Stacks, Hide: i.Hide}
}

var alertRank = map[string]int{levelWrong: 0, levelUnknown: 1, levelWaiting: 2, levelInfo: 3}

// dashboardNews joins the attention queue with what only a stack's row says,
// such as a newer image, so that everything the headline counts has an alert.
// News is listed and counted neither as needed nor as waiting. told are the
// names the alerts say it of: their rows do not say it again. What is hidden
// gets none: a row says nothing more of it here.
func dashboardNews(items, away []attentionItem, rows []stackRow, multi bool, role may) (alerts []dashAlert, more int, told map[string]bool, needs, waits int) {
	named, hostItem := map[string]bool{}, map[string]bool{}
	// quiet is how bad the worst hidden message of a stack is.
	quiet, quietHost := map[string]int{}, map[string]bool{}
	for _, item := range away {
		if id, ok := strings.CutPrefix(item.Href, hostsPath+"/"); ok && !strings.Contains(id, "/") {
			quietHost[id] = true
		}
		key := cmp.Or(stackOf(item.Href), item.about.Stack)
		if key == "" || item.code == findings.StackNoBackup {
			continue
		}
		if rank, ok := quiet[key]; !ok || alertRank[item.Level()] < rank {
			quiet[key] = alertRank[item.Level()]
		}
	}
	needed, waiting := map[string]bool{}, map[string]bool{}
	told = map[string]bool{}
	on := map[string]string{}
	for _, row := range rows {
		if multi {
			on[row.At] = "on " + row.HostName
		}
	}
	for n, item := range items {
		// A stack's item is known by the stack's "host/name", any other by its
		// title.
		key := cmp.Or(stackOf(item.Href), item.Title)
		// A stack's row says nothing of having no backup, so what it does say
		// still gets its own alert.
		backup := item.code == findings.StackNoBackup
		named[key] = named[key] || !backup
		if id, ok := strings.CutPrefix(item.Href, hostsPath+"/"); ok && !strings.Contains(id, "/") {
			hostItem[id] = true
		}
		// An inventory that was not read is said by the headline itself.
		switch level := item.Level(); {
		case level == levelWaiting:
			waiting[key] = true
		case level != levelInfo && item.Kind != kindUnavailable:
			needed[key] = true
		}
		if n < attentionPanelLimit {
			item.Meta = cmp.Or(item.Meta, on[key])
			alerts = append(alerts, alertOf(item))
			told[key] = told[key] || !backup
		}
	}
	more = max(len(items)-attentionPanelLimit, 0)
	for _, row := range rows {
		// A silent host's own item speaks for its stacks.
		if row.Level == levelUnknown && hostItem[row.HostID] {
			told[row.At] = true
			continue
		}
		if row.Level == levelUnknown && quietHost[row.HostID] {
			continue
		}
		if _, listed := alertRank[row.Level]; named[row.At] || !listed {
			continue
		}
		// What the row says is no worse than what was hidden of it.
		if rank, ok := quiet[row.At]; ok && rank <= alertRank[row.Level] {
			continue
		}
		action, href := "Open", stackHref(row.At)
		switch {
		case role.CanRun() && row.Updates > 0:
			action = "Review"
		case role.CanOwn() && row.Words == wordsPinned && row.EditHref != "":
			action, href = "Edit", row.EditHref
		}
		alerts = append(alerts, dashAlert{Level: row.Level, Subject: row.Name, Href: stackHref(row.At), On: on[row.At], Text: row.Words,
			Actions: []alertAction{{Label: action, Href: href, Aria: action + ": " + row.Name}}})
		told[row.At] = true
		switch row.Level {
		case levelWaiting:
			waiting[row.At] = true
		case levelWrong, levelUnknown:
			needed[row.At] = true
		}
	}
	slices.SortStableFunc(alerts, func(a, b dashAlert) int { return alertRank[a.Level] - alertRank[b.Level] })
	for name := range waiting {
		if !needed[name] {
			waits++
		}
	}
	return alerts, more, told, len(needed), waits
}

func (h *homePages) dashboardRead(r *http.Request, scope hostScope) dashboardView {
	ctx := r.Context()
	role := mayOf(r)
	// The hosts are asked first, together with the reads other pages share, so
	// that the queue has their containers. A host with stacks is read as the
	// Stacks page reads it; one without is only counted, so a recent read does.
	ages := map[string]time.Duration{}
	// Which hosts have stacks, the queue and the rows are of one reading.
	inv := h.inventory(r.Context())
	if h.fleetOn(r) {
		bound := map[string]bool{}
		for _, s := range inv.stacks {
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
	snap := h.attentionOf(r, inv, reading...)
	in := snap.Input
	stacks := slices.DeleteFunc(slices.Clone(snap.Stacks), func(s *store.Stack) bool { return !scope.Covers(cmp.Or(s.Host, hostdeploy.LocalHost)) })
	rows := h.stacks.stackRows(r, stacks, live.hosts)
	groups := h.groups.groupsInView(r, scope)
	v := dashboardView{may: role, Unread: in.StacksRead == findings.Failed,
		Hosts: hostList{History: h.history() != nil}}
	// A host's own readings are not a held person's to see.
	held := auth.Held(r.Context())
	if !held {
		v.Hosts.Rows = h.hosts.hostRows(r, scope, h.liveAllowed(r), snap.Stacks, in.StacksRead == findings.Failed)
	}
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
	for i := range v.Hosts.Rows {
		host := &v.Hosts.Rows[i]
		if host.Local && localReading || slices.Contains(reading, host.ID) {
			host.setReading()
		} else if host.Local && in.ContainersRead == findings.Failed && host.Level == levelOK {
			host.setNotRead()
		}
	}
	v.Stacks = buildStacks(rows, in.Unreadable, h.atOf, groups, viewOf(r, "dashboard"), role)
	for _, name := range readingNames {
		snap.NotRead = slices.DeleteFunc(snap.NotRead, func(n string) bool { return n == name })
	}
	queue := h.scopedQueue(r, snap, scope)
	v.Hidden = len(queue.hidden)
	var told map[string]bool
	input := headlineInput{StacksUnavailable: in.StacksRead == findings.Failed, ContainersUnavailable: in.ContainersRead == findings.Failed && scope.Covers(hostdeploy.LocalHost),
		NotRead: queue.NotRead, Reading: readingNames, Items: v.Stacks.Items}
	v.Alerts, v.MoreAlerts, told, input.Needs, input.Waits = dashboardNews(queue.Items, queue.hidden, rows, v.Stacks.Multi, role)
	for _, item := range queue.hidden {
		if !item.Other && item.Level() != levelWaiting && item.Level() != levelInfo {
			input.Hidden++
		}
	}
	v.Stacks.tell(told)
	v.Stacks.Usage = !held
	for i, host := range v.Hosts.Rows {
		v.Hosts.Rows[i].Told = told[host.Title]
	}
	v.OtherAlerts = queue.Others[:min(len(queue.Others), attentionPanelLimit)]
	v.MoreOthers = len(queue.Others) - len(v.OtherAlerts)

	if scope.Covers(hostdeploy.LocalHost) && in.ContainersRead != findings.Failed {
		count.add(snap.Containers, false)
	}
	v.Others = count.others

	v.Headline = headline{Text: headlineText(input), Behind: behindText(input, v.Hosts.Rows, count)}
	return v
}

// behindText is the counts the headline opens into.
func behindText(in headlineInput, hostList []hostRow, c containerCount) string {
	var out []string
	if len(hostList) > 1 && len(in.Reading) == 0 {
		answer := 0
		for _, host := range hostList {
			if host.Refused == "" && host.Words != hostNotConnected {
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
		// Said by Engine, this machine's containers too.
		return d.Engine != nil && (i.Kind == kindUnavailable || i.Href == "/containers?host="+hostdeploy.LocalHost)
	})
	d.Alerts, _, _, _, _ = dashboardNews(items, nil, nil, false, d.may)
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
	h.renderPacked(w, r, "dashboard-body", h.dashboardRead(r, scope))
}
