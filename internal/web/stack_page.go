package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// A stack's page: its head and its news. stack_services.go has its Overview.

// stackHead is the mark at the top of a stack's page. Nothing in it is a guess:
// a state that was not read is unknown, never fine.
type stackHead struct {
	Level, Sentence string
	// Known is whether Total and Up were read from containers that answer now.
	Known     bool
	Total, Up int
}

// alertButton is what a stack's alert offers beyond a link: plan, update or
// review.
type alertButton struct{ Kind, Label string }

// stackAlert is one piece of news on a stack's page.
type stackAlert struct {
	Level, Subject, Href, Text, Why string
	At                              time.Time
	AtLabel                         string
	ID                              string
	Buttons                         []alertButton
	Links                           []alertAction
}

// pageNews is what the stack's records and its host have to say, one line for
// each cause: what follows from it is behind the line. The containers and a host
// that does not answer speak for themselves (stackOverview).
func (h *stackPages) pageNews(ctx context.Context, d *stackDetailData, stack *store.Stack) []stackAlert {
	var out []stackAlert
	add := func(a stackAlert) { out = append(out, a) }
	planButtons := func() []alertButton {
		if !d.CanRun() || d.Silent != "" || d.EngineAlignment.Blocked || d.LocalDeploysOff != "" || !d.HostDeploy {
			return nil
		}
		return []alertButton{{Kind: "plan", Label: "Plan"}}
	}
	page := stackHref(h.at(stack))
	history := []alertAction{{Label: "History", Href: page + "?tab=history"}}
	if stack.Host != "" && h.fleet != nil && d.Silent == "" {
		if host, paired := h.fleet.dir.Get(stack.Host); paired && accessOf(host).ReadOnly {
			href := "/hosts/" + url.PathEscape(stack.Host)
			if !d.Opens(href) {
				href = ""
			}
			add(stackAlert{Level: levelInfo, Subject: host.Name, Href: href, Text: "is read-only", Why: textReadOnly(host.Name)})
		}
	}
	if d.HostActionsUnknown && d.Silent == "" && d.CanRun() {
		add(stackAlert{Level: levelUnknown, Subject: d.HostName, Text: "could not be asked", Why: "It cannot deploy now or could not be asked, so only Plan is shown."})
	}
	// A note of an unresolved request is what its own line says.
	switch {
	case d.HostPending && (d.LastAttempt == nil || !d.LastAttempt.Unresolved()):
		add(stackAlert{Level: levelUnknown, ID: "stack-host-note", Text: "Deploy outcome unknown", Why: d.HostNote, Links: history})
	case d.HostNote != "" && !d.HostPending:
		add(stackAlert{Level: levelUnknown, ID: "stack-host-note", Text: "Deploy records not readable", Why: d.HostNote})
	}
	if a := h.moves.moveAlert(ctx, stack); a != nil {
		add(*a)
	}
	// failed is a deploy that did not end well, which its own line says
	// (ui/host-record): that the source is not deployed follows from it.
	failed := d.LastAttempt != nil && hostdeploy.IsDeploy(d.LastAttempt.ActionName()) && !h.atWork(d.LastAttempt)
	held := h.Deploys.Requests.AgentSourceHeld(stack.ID)
	if held != nil {
		const until = " Nothing deploys it on its own until a person has applied its plan and that succeeded: "
		a := stackAlert{Level: levelWaiting, ID: "stack-agent-source", Text: "An agent wrote its source", Why: "Nobody has applied it yet.", Buttons: planButtons()}
		switch {
		case errors.Is(held, hostdeploy.ErrMovedSource):
			a.ID, a.Text, a.Why = "stack-moved-source", "Its repository moved", "It has another address, branch or folder."
		case errors.Is(held, hostdeploy.ErrRestoredSource):
			a.ID, a.Text, a.Why = "stack-restored-source", "Earlier files restored", "An earlier version of its files was restored."
		case errors.Is(held, hostdeploy.ErrProposedSource):
			a.ID, a.Text, a.Why = "stack-proposed-source", "A proposal was accepted", "Nobody has applied it yet."
		case !errors.Is(held, hostdeploy.ErrAgentSource):
			a.Level, a.Text, a.Why = levelUnknown, "Who wrote its source is not known", "Whether an agent wrote it cannot be read."
		}
		a.Why += until + "triggers, schedules, auto-deploy, updates, jobs and tokens are refused, a scheduled stop too, so the app keeps running. A change of the files after Plan needs another one. Stop here still works."
		add(a)
	}
	if d.Waiting != nil {
		a := stackAlert{Level: levelWaiting, ID: "stack-waiting", Text: "Waiting for approval"}
		if d.Waiting.Expired {
			a.Text = "Approval expired"
		}
		if d.HostDeploy && d.CanRun() {
			a.Buttons = []alertButton{{Kind: "review", Label: "Review"}}
		}
		add(a)
	}
	if a := h.repositories.changeAlert(stack); a != nil {
		if d.CanOwn() {
			a.Links = []alertAction{{Label: "Review", Href: page + "/change", Aria: "Review the pending change"}}
		}
		add(*a)
	}
	// Held source has its own alert above. A version gone back to says on its own
	// line that the files are newer, until more is saved.
	if d.Undeployed && !failed && held == nil && (d.Earlier == nil || d.Earlier.Edited) {
		add(stackAlert{Level: levelWaiting, ID: "stack-ahead", Text: "Changes not deployed", Why: "The saved source differs from the last deploy.", Buttons: planButtons()})
	}
	if d.SourceUnknown {
		add(stackAlert{Level: levelUnknown, ID: "stack-source-unknown", Text: "Source not readable", Why: "The stack's files, or those its recipe imports, cannot be read, so Brine cannot say whether they differ from the last deploy. A plan says why.", Buttons: planButtons()})
	}
	if d.NewerRecipe {
		add(stackAlert{Level: levelInfo, ID: "stack-recipe", Text: "Newer recipe", Links: []alertAction{{Label: "Review", Href: page + "/recipe", Aria: "Review the newer recipe"}}})
	}
	// The Dashboard's line of newer images, from the same counts.
	switch words := updateWords(h.updates.updateCounts(stack)); words {
	case wordsUpdate:
		a := stackAlert{Level: levelInfo, ID: "stack-update", Text: capitalize(words)}
		if d.HostCanUpdate && planButtons() != nil {
			a.Buttons = []alertButton{{Kind: "update", Label: "Review"}}
		}
		add(a)
	case wordsPinned:
		a := stackAlert{Level: levelInfo, ID: "stack-update", Text: capitalize(words)}
		switch {
		case d.CanOwn() && !h.readOnly(stack):
			a.Links = []alertAction{{Label: "Edit", Href: page + "/edit", Aria: "Edit the recipe"}}
		case d.CanRun():
			a.Links = []alertAction{{Label: "Compose", Href: page + "?tab=compose"}}
		}
		add(a)
	}
	if s := d.GitAutoStatus; s != nil && d.GitAutoDeploys && (s.State == "failed" || s.State == "unknown") {
		// A pass that sent a deploy has that deploy's alert.
		if !(failed && s.Commit != "" && !s.At.Before(d.LastAttempt.Sent())) {
			level := map[string]string{"failed": levelWrong, "unknown": levelUnknown}[s.State]
			add(stackAlert{Level: level, Text: "Auto-deploy " + s.State, Why: s.Reason, At: s.At, Links: []alertAction{{Label: "Git", Href: page + "?tab=compose"}}})
		}
	}
	slices.SortStableFunc(out, func(a, b stackAlert) int {
		return cmp.Compare(levelRank[a.Level], levelRank[b.Level])
	})
	return out
}

// atWork is whether a request that was sent is still taken to be at work.
func (h *stackPages) atWork(rec *hostdeploy.Record) bool {
	return !rec.Fenced && (rec.Outcome == "" || rec.Outcome == hostdeploy.OutcomeRunning) && time.Since(rec.Sent()) <= h.Deploys.PendingAfter()
}

// attemptNews is the last attempt for the head's mark. The page draws its line
// from the record itself.
func (h *stackPages) attemptNews(rec *hostdeploy.Record) []stackAlert {
	switch {
	case rec == nil:
		return nil
	case h.atWork(rec) && rec.ActionName() == hostdeploy.ActionJobStart:
		// "Start of job x running" would read as if the job ran.
		return []stackAlert{{Level: levelRunning, Text: capitalize(underWay(rec))}}
	case h.atWork(rec):
		return []stackAlert{{Level: levelRunning, Text: capitalize(findings.ActionWord(findings.RecordAction(rec))) + " running"}}
	case rec.Unresolved() || rec.Outcome == hostdeploy.OutcomeUnknown:
		return []stackAlert{{Level: levelUnknown, Text: findings.OutcomeWords(rec)}}
	case rec.NotNowDeclined() != nil:
		return []stackAlert{{Level: levelWaiting, Text: findings.OutcomeWords(rec)}}
	}
	return []stackAlert{{Level: levelWrong, Text: findings.OutcomeWords(rec)}}
}

// pageRow is the stack's row as its page draws it.
func (h *stackPages) pageRow(r *http.Request, stack *store.Stack, on hostReading) stackRow {
	id := cmp.Or(stack.Host, hostdeploy.LocalHost)
	return h.stackRowOf(r, stack, on, id, h.hostName(id))
}

// newsOfRecords is the page's news for a read of the containers alone, so that
// the head's mark does not forget what the records say.
func (h *stackPages) newsOfRecords(r *http.Request, stack *store.Stack) []stackAlert {
	d := &stackDetailData{Stack: stack, Ref: h.at(stack), HostName: h.hostName(cmp.Or(stack.Host, hostdeploy.LocalHost))}
	d.may = mayOf(r)
	d.Silent = h.silentHost(stack)
	d.Waiting = h.deploys.waitingOf(stack.ID)
	d.NewerRecipe = h.newerRecipe(r, stack)
	if auth.CookieAuthenticated(r) {
		d.Undeployed, d.SourceUnknown = h.Deploys.Undeployed(stack), h.Deploys.SourceUnknown(stack)
		d.LastAttempt = h.stackAttempt(r.Context(), stack)
		if waitsInstead(h.waitsOf(r.Context(), mayOf(r), stack), d.LastAttempt) {
			d.LastAttempt = nil
		}
	}
	return slices.Concat(h.pageNews(r.Context(), d, stack), h.attemptNews(d.LastAttempt), h.driftNews(r, stack))
}

// newerRecipe is whether to tell of a newer recipe of the catalog's app: an
// owner's to take. A stack from Git can only be refused it, so it is not told.
func (h *stackPages) newerRecipe(r *http.Request, stack *store.Stack) bool {
	return mayOf(r).CanOwn() && stack.Git == nil && h.catalog.recipeOf(stack).State == recipeNewer
}

// driftNews is that the last check found the stack changed outside Brine, for
// its mark: the check itself draws the notice (stackDrift).
func (h *stackPages) driftNews(r *http.Request, stack *store.Stack) []stackAlert {
	if auth.CookieAuthenticated(r) && len(h.changedStacks([]*store.Stack{stack})) > 0 {
		return []stackAlert{{Level: levelWrong, Text: "Changed outside Brine"}}
	}
	return nil
}

// stackAttempt is the newest request of the stack that did not end cleanly.
func (h *stackPages) stackAttempt(ctx context.Context, stack *store.Stack) *hostdeploy.Record {
	host, hosted := h.Deploys.Host(stack)
	if !hosted {
		return nil
	}
	return h.lastHostAttempt(ctx, stack.ID, host)
}

// sent is whether a request of the stack has ever been sent. Records that
// cannot be read are not known to hold none.
func (h *stackPages) sent(stack *store.Stack) bool {
	host, hosted := h.Deploys.Host(stack)
	if !hosted {
		return false
	}
	read, err := h.Deploys.Facts(stack, host)
	return err != nil || read.Newest != nil
}

// silentHost says why the stack's host cannot be asked to do anything now, or
// "" when it can.
func (h *stackPages) silentHost(stack *store.Stack) string {
	if stack.Host == "" || h.fleet == nil {
		return ""
	}
	host, paired := h.fleet.dir.Get(stack.Host)
	switch {
	case !paired:
		return "Its host is no longer paired."
	case !host.Connected || host.Refused != "":
		return hostDownText(host)
	}
	return ""
}

// fillStackPage fills what the page shows above and on its Overview.
func (h *stackPages) fillStackPage(r *http.Request, d *stackDetailData, on hostReading, failure *stackAlert) {
	stack := d.Stack
	row := h.pageRow(r, stack, on)
	d.Overview = h.stackOverviewOf(r, stack, on, failure, row)
	d.Address = row.Address
	if d.Reliability != nil && on.known && mayOf(r).CanRun() {
		d.Reliability.CanHold = h.updates.holdable(r.Context(), stack, deploys.ServiceContainers(stack.Name, on.by[stack.Name]))
	}
	if auth.CookieAuthenticated(r) {
		d.Sent = h.sent(stack)
		d.Waits = h.waitsOf(r.Context(), mayOf(r), stack)
		d.LastAttempt = h.stackAttempt(r.Context(), stack)
		if waitsInstead(d.Waits, d.LastAttempt) {
			d.LastAttempt = nil
		}
		if d.LastAttempt != nil {
			d.Deploy = h.deploys.oneRecord(r, d.LastAttempt, nil)
			d.Deploy.Ask, d.Deploy.ReadOutput = d.LastAttempt.Unresolved(), d.Deploy.Course.Wrote
		}
		d.LastDeploy = row.Deployed
		d.Undeployed, d.SourceUnknown, d.NotDeployed = row.Undeployed, row.SourceUnknown, row.NotDeployed
		if d.NotDeployed && d.HostCanUpdate {
			d.HostCanUpdate, d.HostNoUpdate = false, "Nothing to update: this stack was never deployed. Plan it first."
		}
	}
	if on, _ := h.Deploys.Host(stack); on != "" {
		asked, err := h.Deploys.Requests.AsksFirst(stack.ID, stack.CreatedAt, on)
		d.AsksFirst = strings.Join(asked, ", ")
		if err != nil {
			d.AsksFirst = "unknown"
		}
	}
	d.Silent = h.silentHost(stack)
	if d.Silent != "" && d.CanRun() {
		// Every action stays in view, off, with why. None of them can send.
		d.HostCanUpdate, d.HostCanStart, d.HostCanStop, d.HostCanRestart = true, true, true, true
		d.HostCanDown, d.HostCanRunJob, d.HostCanTeardown = true, true, d.CanOwn()
		d.HostNoUpdate, d.HostActionsUnknown = "", false
	}
	d.News = h.pageNews(r.Context(), d, stack)
	d.HasHidden = slices.ContainsFunc(h.Hidden.Records(), func(r hidden.Record) bool { return r.Stack == string(stack.ID) })
	d.Overview.head(slices.Concat(d.News, h.attemptNews(d.LastAttempt), h.driftNews(r, stack)))
	d.DefaultTab = "Overview"
	// A stack with nothing deployed has nothing to overview: it opens where its
	// source is read before the first Plan, unless something is to be done or said
	// first, such as that it is being moved.
	todo := d.Waits.Waiting() || len(d.News) > 0 || len(d.Drafts) > 0 || r.URL.Query().Has("secret") || d.ComposeProject != "" || d.QuadletStop != "" || len(d.ComposeVariables) > 0 || d.BroughtProject != ""
	if d.CanRun() && !todo && d.Overview.Head.Known && d.Overview.Head.Total == 0 && !d.Sent && row.Deployed == nil {
		d.DefaultTab = "Compose"
	}
}

// head adds what the page's news says to the containers' mark.
func (v *stackOverview) head(news []stackAlert) {
	for _, a := range news {
		if levelRank[a.Level] < levelRank[v.Head.Level] {
			v.Head.Level, v.Head.Sentence = a.Level, strings.TrimSpace(a.Subject+" "+a.Text)
		}
	}
}
