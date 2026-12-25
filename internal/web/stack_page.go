package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// A stack's page: its head, its news and its Overview, one row per service.

// stackHead is the mark, name and pips at the top of a stack's page. Nothing in
// it is a guess: a state that was not read is unknown, never fine.
type stackHead struct {
	Level, Sentence string
	Pips            pipsView
	// Known is whether Total and Up were read from containers that answer now.
	Known     bool
	Total, Up int
}

// alertButton is what a stack's alert offers beyond a link: restart (URL),
// plan, update or review.
type alertButton struct{ Kind, Label, URL, Aria string }

// stackAlert is one piece of news on a stack's page.
type stackAlert struct {
	Level, Subject, Href, Text, Tip string
	At                              time.Time
	AtLabel                         string
	ID                              string
	Buttons                         []alertButton
	Links                           []alertAction
}

// serviceRow is one container of a stack. Raw is what the engine reported, set
// when the row is not simply running.
type serviceRow struct {
	ID, Name, Service, Image, Tag string
	Ports                         []string
	Mark, MarkLabel, Raw          string
	Href, LogsHref                string
	// State is the reported state, and Restarts empty when not reported.
	State, Restarts string
	// Base is where start, stop and restart are posted; empty when the row
	// offers none.
	Base                    string
	Running, Problem, Stale bool
}

// serviceView is one service: its one container, or a group of them.
type serviceView struct {
	Name, Mark, MarkLabel, Words string
	Rows                         []serviceRow // problems first
	// Open is whether a group starts open: it has a problem.
	Open bool
}

type stackOverview struct {
	may
	Name     string
	Services []serviceView
	// Jobs are the containers of jobs that ended well: not services, and still
	// within reach.
	Jobs []serviceRow
	Head stackHead
	// News is what the containers have to say.
	News []stackAlert
	// Stale is set for the last report of a host that does not answer.
	Stale     bool
	StaleAt   time.Time
	StaleText string
}

// stackReading reads the containers of one stack from whichever engine runs it.
// failure says why they are not known; a silent host's last report is in the
// reading instead.
func (h *Handler) stackReading(ctx context.Context, stack *store.Stack) (on hostReading, failure string) {
	name := stack.Name
	switch {
	case stack.Host != "":
		// This machine's engine says nothing of a host stack.
		if !h.hostDeployOn() {
			return hostReading{words: "not read"}, "Host deploys are off, so this stack's host cannot be read."
		}
		on = h.readHost(ctx, stack.Host, 0)
		if !on.known && on.stale == nil {
			return on, "The host's containers could not be read. Nothing is known about them from here."
		}
		return on, ""
	case h.localDeploys && h.hostDeploy != nil:
		// Brine's own agent lists them, as a host does, even when it cannot deploy.
		all, err := h.hostContainers(ctx, hostdeploy.LocalHost)
		if err != nil {
			return hostReading{words: "not read"}, "Brine's agent could not list the stack's containers on " + h.machineName(ctx) + ". Nothing is known about them from here."
		}
		return hostReading{known: true, by: all}, ""
	}
	if h.agent == nil || h.agent.Engine() == nil {
		return hostReading{words: "not read"}, "The engine cannot be read on " + h.machineName(ctx) + ". Nothing is known about the stack's containers from here."
	}
	all, err := h.agent.Engine().ListContainers(ctx)
	if err != nil {
		return hostReading{words: "not read"}, "The engine could not list the stack's containers on " + h.machineName(ctx) + ". Nothing is known about them from here."
	}
	mine := byStack(all)[name]
	engine.AttachRestartCounts(ctx, h.agent.Engine(), mine)
	return hostReading{known: true, by: map[string][]engine.ContainerInfo{name: mine}}, ""
}

// stackOverviewOf draws the Overview and the head from one reading and the
// stack's row.
func (h *Handler) stackOverviewOf(r *http.Request, stack *store.Stack, on hostReading, row stackRow) stackOverview {
	name := stack.Name
	v := stackOverview{may: mayOf(r), Name: name}
	containers := on.by[name]
	if !on.known {
		containers, v.Stale, v.StaleAt = on.stale[name], on.stale != nil, on.staleAt
		v.StaleText = on.words
	}
	containers = h.namedImages(h.markWaiting(stack, containers))
	prefix := ""
	if stack.Host != "" {
		prefix = "/hosts/" + url.PathEscape(stack.Host)
	}
	stopped := h.stoppedByBrine(stack)
	toRow := func(c engine.ContainerInfo) serviceRow {
		cv := newContainerView(c, name)
		id := url.PathEscape(c.ID)
		out := serviceRow{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Service: cv.Service, Image: c.Image, Tag: imageTag(c.Image),
			Ports: c.Ports, Running: cv.Running, Problem: cv.Problem && serviceMark(c, stopped) != levelOff, Stale: v.Stale, State: c.State, Restarts: cv.Restarts,
			Href: prefix + "/containers/" + id, LogsHref: "/stacks/" + url.PathEscape(name) + "?tab=logs&service=" + url.QueryEscape(strings.TrimPrefix(c.Name, "/"))}
		cl := classifyContainer(c)
		out.Mark = serviceMark(c, stopped)
		out.MarkLabel = out.Service + " " + strings.ToLower(cl.Label)
		if cl.Class != "running" || v.Stale {
			out.Raw = strings.TrimSpace(cmp.Or(c.Status, c.State) + healthNote(c) + restartNote(c))
		}
		if v.Stale {
			out.Mark, out.MarkLabel = levelUnknown, "Last reported; its host does not answer"
		} else {
			if v.CanRun() {
				out.Base = "/web" + prefix + "/containers/" + id
			}
		}
		return out
	}

	shown := serviceContainers(name, containers)
	index := map[string]int{}
	var pipList []pip
	for _, c := range shown {
		row := toRow(c)
		i, ok := index[row.Service]
		if !ok {
			i = len(v.Services)
			index[row.Service] = i
			v.Services = append(v.Services, serviceView{Name: row.Service})
		}
		v.Services[i].Rows = append(v.Services[i].Rows, row)
		pipList = append(pipList, pip{State: pipState(c, v.Stale, stopped), Name: row.Service})
	}
	for _, c := range containers {
		if !slices.ContainsFunc(shown, func(s engine.ContainerInfo) bool { return s.ID == c.ID }) {
			v.Jobs = append(v.Jobs, toRow(c))
		}
	}
	for i := range v.Services {
		s := &v.Services[i]
		slices.SortStableFunc(s.Rows, func(a, b serviceRow) int { return levelRank[a.Mark] - levelRank[b.Mark] })
		s.Mark, s.MarkLabel = s.Rows[0].Mark, s.Rows[0].MarkLabel
		bad, up := 0, 0
		for _, row := range s.Rows {
			if row.Problem {
				bad++
			}
			if row.Running {
				up++
			}
		}
		s.Open = bad > 0
		switch {
		case v.Stale:
			s.Words = "last reported"
		case bad > 0:
			s.Words = fmt.Sprintf("%d of %d need a look", bad, len(s.Rows))
		case up < len(s.Rows):
			s.Words = fmt.Sprintf("%d of %d running", up, len(s.Rows))
		}
	}
	// Services with something wrong stand first.
	slices.SortStableFunc(v.Services, func(a, b serviceView) int {
		rank := func(s serviceView) int {
			if s.Mark == levelWrong || s.Mark == levelUnknown {
				return levelRank[s.Mark]
			}
			return levelRank[levelOK]
		}
		return rank(a) - rank(b)
	})

	v.Head = stackHead{Level: row.Level, Sentence: row.Words, Pips: pips(pipList), Known: on.known}
	if on.known {
		for _, c := range containers {
			v.Head.Total++
			if newContainerView(c, name).Running {
				v.Head.Up++
			}
		}
	} else if !v.Stale {
		v.Head.Level, v.Head.Sentence = levelUnknown, "Container inventory unavailable; the last state is unknown."
	}
	if v.Head.Sentence == "" {
		v.Head.Sentence = "Running"
	}
	if on.known {
		v.News = serviceNews(v)
	}
	return v
}

// pipState is containerSays' reading, or stale.
func pipState(c engine.ContainerInfo, stale, stopped bool) string {
	if stale {
		return "stale"
	}
	state, _, _ := containerSays(c, stopped)
	return state
}

// serviceAlerts is how many services are named one by one.
const serviceAlerts = 3

// serviceNews is an alert for each service with a container that is wrong or
// not known. Containers an update set aside have their own alert.
func serviceNews(v stackOverview) []stackAlert {
	var out []stackAlert
	more := 0
	for _, s := range v.Services {
		i := slices.IndexFunc(s.Rows, func(r serviceRow) bool { return r.Mark == levelWrong || r.Mark == levelUnknown })
		if i < 0 || strings.HasSuffix(s.Rows[i].MarkLabel, " set aside") {
			continue
		}
		if len(out) == serviceAlerts {
			more++
			continue
		}
		row := s.Rows[i]
		text := strings.TrimPrefix(row.MarkLabel, row.Service+" ")
		switch text {
		case "unhealthy", "restarting":
			text = "is " + text
		case "failed":
			text = "crashed"
		case "unknown":
			text = "state not known"
		case "waiting for storage":
			text = "waits for its storage"
		}
		a := stackAlert{Level: row.Mark, Subject: s.Name, Href: row.Href, Text: text, Tip: row.Raw,
			Links: []alertAction{{Label: "Logs", Href: row.LogsHref, Aria: "Logs of " + s.Name}}}
		if row.Base != "" {
			a.Buttons = []alertButton{{Kind: "restart", Label: "Restart", URL: row.Base + "/restart", Aria: "Restart " + row.Name}}
		}
		out = append(out, a)
	}
	if more > 0 {
		out = append(out, stackAlert{Level: levelWrong, Text: fmt.Sprintf("%d more services need a look", more)})
	}
	return out
}

// pageNews is what the stack's records and its host have to say, the host
// first. The containers speak for themselves (serviceNews).
func (h *Handler) pageNews(d *stackDetailData, stack *store.Stack) []stackAlert {
	var out []stackAlert
	planButtons := func(kind, label string) []alertButton {
		if !d.CanRun() || d.Silent != "" || d.EngineAlignment.Blocked || d.LocalDeploysOff != "" || !d.HostDeploy {
			return nil
		}
		return []alertButton{{Kind: kind, Label: label}}
	}
	history := "/stacks/" + url.PathEscape(stack.Name) + "?tab=history"
	if stack.Host != "" {
		var host hosts.Host
		paired := false
		if h.hosts != nil {
			host, paired = h.hosts.dir.Get(stack.Host)
		}
		hostPage := "/hosts/" + url.PathEscape(stack.Host)
		switch {
		case !h.hostDeployOn():
			out = append(out, stackAlert{Level: levelUnknown, Subject: "Host deploys", Text: "are off, so this stack's host cannot be read"})
		case h.hosts == nil:
		case !paired:
			out = append(out, stackAlert{Level: levelUnknown, Subject: "This stack's host", Text: "has been removed", Tip: "Its host is no longer paired. Containers, volumes and files there stay, and Brine cannot tell what runs."})
		case d.Silent != "":
			a := stackAlert{Level: levelUnknown, ID: "stack-host-silent", Subject: host.Name, Href: hostPage, Text: "does not answer", Tip: hostDownText(host) + " What is shown is what it last reported.",
				Links: []alertAction{{Label: "Ask again", Href: "/stacks/" + url.PathEscape(stack.Name)}, {Label: "Host", Href: hostPage}}}
			if host.Refused != "" {
				a.Text = "was refused"
			} else {
				a.At, a.AtLabel = host.LastSeen, "last seen"
			}
			out = append(out, a)
		case accessOf(host).ReadOnly:
			out = append(out, stackAlert{Level: levelWaiting, Subject: host.Name, Href: hostPage, Text: "is read-only", Tip: textReadOnly(host.Name)})
		}
	}
	if d.HostActionsUnknown && d.Silent == "" && d.CanRun() {
		out = append(out, stackAlert{Level: levelUnknown, Subject: d.HostName, Text: "could not be asked what it offers, so only Plan is shown"})
	}
	// A note of an unresolved request is what the last attempt's alert says.
	if d.HostNote != "" && !(d.HostPending && d.LastAttempt != nil && d.LastAttempt.record.Unresolved()) {
		a := stackAlert{Level: noticeLevel("warn", d.HostNote), ID: "stack-host-note", Text: d.HostNote}
		if d.HostPending {
			a.Links = []alertAction{{Label: "History", Href: history}}
		}
		out = append(out, a)
	}

	if a := h.moveAlert(stack); a != nil {
		out = append(out, *a)
	}
	if a := d.LastAttempt; a != nil {
		r := a.record
		if !r.Fenced && (r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning) && time.Since(a.started) <= h.pendingAfter() {
			out = append(out, stackAlert{Level: levelWaiting, Text: capitalize(actionWord(a.Action)) + " running", At: a.started,
				Links: []alertAction{{Label: "Watch", Href: history}}})
		} else {
			alert := stackAlert{Level: levelWrong, Text: outcomeWords(r), At: a.started,
				Links: []alertAction{{Label: "History", Href: history}}}
			item, _ := deployAttention(stackDeploy{Stack: stack.Name, HostName: d.HostName, Record: r}, time.Now(), h.pendingAfter())
			switch {
			case r.Unresolved():
				// It blocks the next deploy: one alert says both.
				alert.Text, alert.Tip = alert.Text+": the request to "+d.HostName+" has no final answer", item.Reason
			case a.Tone == attentionUnknown:
				alert.Level = levelUnknown
				fallthrough
			case item.Reason != "":
				alert.Text += ". " + item.Reason
			}
			out = append(out, alert)
		}
	}
	var held error
	if h.hostDeploy != nil {
		held = h.hostDeploy.AgentSourceHeld(stack.Name)
	}
	if held != nil {
		a := stackAlert{Level: levelWaiting, ID: "stack-agent-source", Text: "An agent wrote its source. Nothing deploys it on its own until a person has applied its plan and that succeeded.",
			Tip: "Triggers, schedules, auto-deploy, updates, jobs and tokens are refused until then, a scheduled stop too, so the app keeps running. A change of the files after Plan needs another one. Stop here still works.", Buttons: planButtons("plan", "Plan")}
		if errors.Is(held, hostdeploy.ErrMovedSource) {
			a.ID, a.Text = "stack-moved-source", "Its repository has another address, branch or folder. Nothing deploys it on its own until a person has applied its plan and that succeeded."
		} else if !errors.Is(held, hostdeploy.ErrAgentSource) {
			a.Level, a.Text = levelUnknown, "Whether an agent wrote its source cannot be read, so nothing deploys it on its own."
		}
		out = append(out, a)
	}
	if d.Waiting != nil {
		a := stackAlert{Level: levelWaiting, ID: "stack-waiting", Text: "Waiting for approval"}
		if d.Waiting.Expired {
			a.Text = "Approval expired"
		}
		if d.HostDeploy && d.CanRun() {
			a.Buttons = []alertButton{{Kind: "review", Label: "Review"}}
		}
		out = append(out, a)
	}
	if a := h.changeAlert(stack); a != nil {
		if d.CanOwn() {
			a.Links = []alertAction{{Label: "Review", Href: "/stacks/" + url.PathEscape(stack.Name) + "/change", Aria: "Review the pending change"}}
		}
		out = append(out, *a)
	}
	if d.Deployed.State == "unknown" && d.Deployed.Show {
		out = append(out, stackAlert{Level: levelUnknown, Text: capitalize(d.Deployed.Label), Tip: d.Deployed.Note})
	}
	// Held source has its own alert above, and a version gone back to has too.
	if d.Undeployed && held == nil && d.Earlier == nil {
		out = append(out, stackAlert{Level: levelWaiting, ID: "stack-ahead", Text: "Not deployed: the saved source differs from the last deploy", Buttons: planButtons("plan", "Plan")})
	}
	if s := d.GitAutoStatus; s != nil && d.GitAutoDeploys && (s.State == "failed" || s.State == "unknown") {
		level := map[string]string{"failed": levelWrong, "unknown": levelUnknown}[s.State]
		out = append(out, stackAlert{Level: level, Text: "Auto-deploy " + s.State, Tip: s.Reason, At: s.At,
			Links: []alertAction{{Label: "Git", Href: "/stacks/" + url.PathEscape(stack.Name) + "?tab=compose"}}})
	}
	if u := d.Updates; u != nil {
		if len(u.Available) > 0 {
			out = append(out, stackAlert{Level: levelWaiting, Text: "Image update waiting", Tip: "A newer image exists for " + strings.Join(u.Available, ", ") + ".",
				Buttons: planButtons("update", "Update")})
		}
		if len(u.Newer) > 0 {
			out = append(out, stackAlert{Level: levelWaiting, Text: "Newer version of " + strings.Join(u.Newer, ", "), Tip: "A later version tag exists. Details offers the change."})
		}
		if len(u.Pinned) > 0 {
			out = append(out, stackAlert{Level: levelWaiting, Text: "Pin outdated", Tip: "The tag has a newer image than the digest the stack file pins. Details has the new digest."})
		}
	}
	slices.SortStableFunc(out, func(a, b stackAlert) int {
		return cmp.Compare(levelRank[a.Level], levelRank[b.Level])
	})
	return out
}

// actionWord is a recorded action in plain words.
func actionWord(action string) string {
	switch {
	case action == hostdeploy.ActionUp:
		return "deploy"
	case strings.HasPrefix(action, "recover "):
		return "recovery"
	}
	return action
}

// pageRow is the stack's row as its page draws it.
func (h *Handler) pageRow(r *http.Request, stack *store.Stack, on hostReading) stackRow {
	id := cmp.Or(stack.Host, hostdeploy.LocalHost)
	return h.stackRowOf(stack, on, id, h.hostName(id), auth.CookieAuthenticated(r) && h.hostDeploy != nil)
}

// newsOfRecords is the page's news for a read of the containers alone, so that
// the head's mark does not forget what the records say.
func (h *Handler) newsOfRecords(r *http.Request, stack *store.Stack) []stackAlert {
	d := &stackDetailData{Stack: stack, HostName: h.hostName(cmp.Or(stack.Host, hostdeploy.LocalHost))}
	d.setMay(mayOf(r))
	d.Silent = h.silentHost(stack)
	d.Waiting = h.waitingOf(stack.Name)
	if auth.CookieAuthenticated(r) {
		d.Deployed = h.deployedRevision(r.Context(), stack)
		d.Undeployed = h.undeployed(stack)
		d.LastAttempt = h.stackAttempt(stack)
	}
	return h.pageNews(d, stack)
}

// stackAttempt is the newest request of the stack that did not end cleanly.
func (h *Handler) stackAttempt(stack *store.Stack) *lastAttempt {
	host, hosted := h.deployHost(stack)
	if !hosted || h.hostDeploy == nil {
		return nil
	}
	return h.lastHostAttempt(stack.Name, host)
}

// sent is whether a request of the stack has ever been sent. Records that
// cannot be read are not known to hold none.
func (h *Handler) sent(stack *store.Stack) bool {
	host, hosted := h.deployHost(stack)
	if !hosted || h.hostDeploy == nil {
		return false
	}
	read, err := h.readDeployFacts(stack, host)
	return err != nil || read.newest != nil
}

// silentHost says why the stack's host cannot be asked to do anything now, or
// "" when it can.
func (h *Handler) silentHost(stack *store.Stack) string {
	if stack.Host == "" || h.hosts == nil {
		return ""
	}
	host, paired := h.hosts.dir.Get(stack.Host)
	switch {
	case !paired:
		return "Its host is no longer paired."
	case !host.Connected || host.Refused != "":
		return hostDownText(host)
	}
	return ""
}

// fillStackPage reads what the page shows above and on its Overview.
func (h *Handler) fillStackPage(r *http.Request, d *stackDetailData) {
	stack := d.Stack
	on, _ := h.stackReading(r.Context(), stack)
	row := h.pageRow(r, stack, on)
	d.Overview = h.stackOverviewOf(r, stack, on, row)
	d.Address, d.Version = row.Address, row.Version
	if d.Reliability != nil && on.known && mayOf(r).CanRun() {
		d.Reliability.CanHold = h.holdable(r.Context(), stack, serviceContainers(stack.Name, on.by[stack.Name]))
	}
	if auth.CookieAuthenticated(r) {
		d.Sent = h.sent(stack)
		d.LastAttempt = h.stackAttempt(stack)
		d.LastDeploy = row.Deployed
		d.Undeployed, d.NotDeployed = row.Undeployed, row.NotDeployed
		if d.NotDeployed && d.HostCanUpdate {
			d.HostCanUpdate, d.HostNoUpdate = false, "Nothing to update: this stack was never deployed. Plan it first."
		}
	}
	d.ShowTarget = h.hosts != nil && (stack.Host != "" || len(h.hosts.dir.List()) > 0)
	d.Silent = h.silentHost(stack)
	if d.Silent != "" && d.CanRun() {
		// Every action stays in view, off, with why. None of them can send.
		d.HostCanUpdate, d.HostCanStart, d.HostCanStop, d.HostCanRestart = true, true, true, true
		d.HostCanDown, d.HostCanRunJob, d.HostCanTeardown = true, true, d.CanOwn()
		d.HostNoUpdate, d.HostActionsUnknown = "", false
	}
	d.News = h.pageNews(d, stack)
	d.Overview.head(d.News)
	d.DefaultTab = "Overview"
	// A stack with nothing deployed has nothing to overview: it opens where its
	// source is read before the first Plan.
	if d.CanRun() && d.Overview.Head.Known && d.Overview.Head.Total == 0 && !d.Sent && row.Deployed == nil {
		d.DefaultTab = "Compose"
	}
}

// head adds what the page's news says to the containers' mark.
func (v *stackOverview) head(news []stackAlert) {
	for _, a := range news {
		if levelRank[a.Level] < levelRank[v.Head.Level] {
			v.Head.Level, v.Head.Sentence = a.Level, a.Text
		}
	}
}
