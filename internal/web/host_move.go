package web

// Moving a stack to another host with its data. Package moves leads it; here is
// what it needs of the stack, its pages and its API.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// EnableMoves is startup-only, before requests are served.
func (h *Handler) EnableMoves(s *moves.Service) { h.moves = s }

func (h *Handler) mountMoves(r chi.Router) {
	r.Get("/stacks/{name}/move", h.movePage)
	r.Get("/web/stacks/{name}/move", h.movePanel)
	r.Post("/web/stacks/{name}/move/review", h.moveAction(h.moveReview))
	r.Post("/web/stacks/{name}/move/start", h.moveAction(h.moveStart))
	r.Post("/web/stacks/{name}/move/cancel", h.moveAction(h.moveCancel))
	r.Post("/web/stacks/{name}/move/continue", h.moveAction(h.moveContinue))
	r.Post("/web/stacks/{name}/move/return", h.moveAction(h.moveReturn))
	r.Post("/web/stacks/{name}/move/unmark", h.moveAction(h.moveUnmark))
	r.Get("/api/stacks/{name}/move", h.moveAPI)
}

func stackID(st *store.Stack) string { return webhooks.StackID(st.Name, st.CreatedAt) }

// ---------------------------------------------------------------- the work

// movedStack is the stack of m, and not a later one of its name.
func (h *Handler) movedStack(m moves.Move) (*store.Stack, error) {
	st, err := h.store.Get(m.Stack)
	if errors.Is(err, store.ErrStackNotFound) || err == nil && stackID(st) != m.StackID {
		return nil, hostdeploy.ErrStackGone
	}
	return st, err
}

// MoveInput is what a move plans of its stack on host, which is one of its two.
// The person typed the stack's name.
func (h *Handler) MoveInput(ctx context.Context, m moves.Move, host string, action hostdeploy.Action) (hostdeploy.PlanInput, error) {
	if _, err := h.movedStack(m); err != nil {
		return hostdeploy.PlanInput{}, err
	}
	in, _, err := h.deploys.Input(ctx, m.Stack, m.By.Name, action, m.Stack, nil)
	in.Host = host
	return in, err
}

// MoveAgainst is what in Brine stands against a move, all of it at once, and whether
// both hosts can be asked too.
func (h *Handler) MoveAgainst(ctx context.Context, m moves.Move) (out []moves.Reason, asked bool) {
	add := func(code, detail, remedy string) {
		out = append(out, moves.Reason{Code: code, Detail: detail, Remedy: remedy})
	}
	st, err := h.movedStack(m)
	if err != nil {
		add("stack_gone", "the stack is no longer in Brine, or cannot be read", "")
		return out, false
	}
	if at, _ := h.deploys.Host(st); at != m.From.ID {
		add("target_changed", "the stack's target has changed", "review the move again")
	}
	if m.From.ID == m.To.ID {
		add("same_host", "the stack is on that host already", "choose another one")
		return out, false
	}
	if st.Approval != nil && st.Approval.Required {
		add("approval_needed", "the stack needs a second person, whom a move does not ask", "turn that off in Details for the move, or move the stack by hand")
	}
	if blocking, err := h.hostDeploy.Store.UnresolvedSince(st.Name, st.CreatedAt); err != nil || blocking != nil {
		add("request_unresolved", "a request of the stack has no final answer", "settle it in the stack's History")
	}
	held := h.hostDeploy.AgentSourceHeld(st.Name)
	if code, words := hostdeploy.HeldReason(held); code != "" {
		add(code, words, "")
	} else if held != nil {
		add("agent_source_unknown", "whether an agent wrote the stack's source cannot be read", "")
	}
	asked = held == nil
	for _, host := range []moves.Host{m.From, m.To} {
		if why := moveHostReason(h.hostDeploy.MayMove(ctx, host.ID)); why != nil {
			why.Host = host.Name
			out, asked = append(out, *why), false
		}
	}
	if never, err := h.hostDeploy.NeverDeployed(st.Name, m.From.ID); err != nil || never {
		add("not_deployed_by_brine", "Brine has not deployed the stack on "+m.From.Name+", so it does not take it down there by itself", "deploy it there first, or, if it has no data, change its target")
	}
	if own, err := h.runsItself(ctx, st.Name, m.From.ID); err != nil {
		if asked {
			add("containers_unknown", "the stack's containers on "+m.From.Name+" cannot be read", "")
		}
	} else if own {
		add("brine_itself", "the stack runs Brine or this host's agent, which the move needs", "move it by hand")
	}
	return out, asked
}

func moveHostReason(err error) *moves.Reason {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hostdeploy.ErrMoveUnsupported):
		return &moves.Reason{Code: "agent_too_old", Detail: "its agent cannot move stacks", Remedy: "update this host's agent"}
	case errors.Is(err, hostdeploy.ErrNotDeployable), errors.Is(err, hostdeploy.ErrActionUnavailable):
		return &moves.Reason{Code: "no_deploy_access", Detail: "its agent has no deploy access", Remedy: "allow it on the host"}
	case errors.Is(err, hosts.ErrNotFound):
		return &moves.Reason{Code: "host_gone", Detail: "it is no longer paired"}
	}
	return &moves.Reason{Code: "host_unavailable", Detail: "it is not connected, or its engine does not answer", Remedy: "review the move again once it does"}
}

// runsItself reports whether a container of the stack is Brine or the agent.
func (h *Handler) runsItself(ctx context.Context, stack, host string) (bool, error) {
	c, err := h.deploys.Client(host)
	if err != nil {
		return false, err
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	return slices.ContainsFunc(list.GetContainers(), func(c *agentapi.Container) bool { return c.GetStack() == stack && c.GetSelf() }), err
}

// MoveTarget is the deploy ID of the stack's host.
func (h *Handler) MoveTarget(stack string) (string, error) {
	st, err := h.store.Get(stack)
	if err != nil {
		return "", err
	}
	id, ok := h.deploys.Host(st)
	if !ok {
		return "", hostdeploy.ErrNotDeployable
	}
	return id, nil
}

// SetMoveTarget gives the stack its new target. Git auto-deploy goes off first, so
// that a person applies the first plan there.
func (h *Handler) SetMoveTarget(ctx context.Context, m moves.Move, host string) error {
	if host == hostdeploy.LocalHost {
		host = ""
	}
	return h.hostDeploy.SetTarget(hostdeploy.ForMove(ctx), m.Stack, func() error {
		st, err := h.movedStack(m)
		if err != nil {
			return err
		}
		if st.Git != nil && st.Git.AutoDeploy {
			if err := h.deploys.PauseAutoDeploy(m.Stack); err != nil {
				return err
			}
		}
		// As a change of the target by hand is: before and after.
		if err := h.store.RecordChange(m.Stack, m.By.By); err != nil {
			return err
		}
		if err := h.store.SetHost(m.Stack, host); err != nil {
			return err
		}
		return h.store.RecordChange(m.Stack, m.By.By)
	})
}

// ---------------------------------------------------------------- the pages

// moveLink is something to do with the page to do it on.
type moveLink struct{ Text, Href string }

// moveCopy is one volume or folder on the page.
type moveCopy struct {
	Kind, Name, Size, State string
}

type moveReviewView struct {
	ID        string
	Ready     bool
	To        moves.Host
	Measuring string
	Against   []moves.Reason
	Warnings  []moves.Reason
	Copies    []moveCopy
	// Down is how long the app is down, in words.
	Down string
	Tied []moveLink
	// Marked are the hosts with the mark of another move.
	Marked []moves.Host
}

type moveStep struct{ Label, State string }

type moveView struct {
	moves.View
	Tone, Label string
	// App says where the app may run now.
	App        string
	Steps      []moveStep
	Copies     []moveCopy
	Progress   string
	Tied       []moveLink
	OldVolumes []string
	OldFolders []string
	OldLocal   string
	// GitOff says that the stack's Git auto-deploy is off, as the move left it.
	GitOff      bool
	CanCancel   bool
	CanUnasked  bool
	CanContinue bool
	CanReturn   bool
}

type movePanelData struct {
	Stack, CSRF, FromName string
	Move                  *moveView
	Review                *moveReviewView
	Choices               []targetChoice
	// GitAuto says that Git auto-deploy is on.
	GitAuto bool
	// Problem is why nothing is known of the stack's move.
	Problem string
	Polls   bool
	may
}

type movePageData struct {
	pageData
	Panel movePanelData
	Error string
}

// moveAccess admits a signed-in account to a stack's move, and to change it only
// an owner's browser session, which passed the CSRF check.
func (h *Handler) moveAccess(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	stack, ok := h.hostAccess(w, r, write)
	if !ok {
		return nil, false
	}
	if write && !mayOf(r).CanOwn() {
		http.Error(w, "Only an owner can move a stack", http.StatusForbidden)
		return nil, false
	}
	if h.moves == nil {
		http.Error(w, "Moving stacks is not available", http.StatusServiceUnavailable)
		return nil, false
	}
	return stack, true
}

func (h *Handler) movePage(w http.ResponseWriter, r *http.Request) {
	if stack, ok := h.moveAccess(w, r, false); ok {
		h.renderMove(w, r, stack, nil)
	}
}

func (h *Handler) movePanel(w http.ResponseWriter, r *http.Request) {
	if stack, ok := h.moveAccess(w, r, false); ok {
		h.renderPartial(w, r, "stack-move", h.movePanelOf(r, stack))
	}
}

func (h *Handler) renderMove(w http.ResponseWriter, r *http.Request, stack *store.Stack, err error) {
	d := &movePageData{pageData: pageData{Page: "stacks", ParentHref: stackPath(stack.Name)}, Panel: h.movePanelOf(r, stack)}
	if err != nil {
		d.Error = h.moveProblem(err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(moveStatus(err))
	}
	h.render(w, r, "stacks/move.html", d)
}

func stackPath(name string) string { return "/stacks/" + url.PathEscape(name) }

// moveAction serves a form of the page: it goes back to the page, which says why
// when nothing was done.
func (h *Handler) moveAction(do func(*http.Request, *store.Stack) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stack, ok := h.moveAccess(w, r, true)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		if err := do(r, stack); err != nil {
			h.renderMove(w, r, stack, err)
			return
		}
		http.Redirect(w, r, stackPath(stack.Name)+"/move", http.StatusSeeOther)
	}
}

func moveStatus(err error) int {
	switch {
	case errors.Is(err, moves.ErrConfirm), errors.Is(err, errMoveHost):
		return http.StatusBadRequest
	case errors.Is(err, moves.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, hostdeploy.ErrMoveUnread):
		return http.StatusServiceUnavailable
	}
	return http.StatusConflict
}

// moveProblem is why a form did nothing.
func (h *Handler) moveProblem(err error) string {
	for _, known := range []error{moves.ErrNotFound, moves.ErrActive, moves.ErrTooLate, moves.ErrNotReview, moves.ErrRefused, moves.ErrConfirm,
		moves.ErrNotWaiting, moves.ErrNoReturn, moves.ErrLeft, moves.ErrNoMark, errMoveHost} {
		if errors.Is(err, known) {
			return sentence(known.Error()) + "."
		}
	}
	n := h.hostMessage(err)
	return n.Text
}

var errMoveHost = errors.New("choose a paired host to move the stack to")

func (h *Handler) moveReview(r *http.Request, stack *store.Stack) error {
	from, ok := h.deploys.Host(stack)
	if !ok {
		return hostdeploy.ErrNotDeployable
	}
	to := r.PostFormValue("host")
	if to != hostdeploy.LocalHost {
		if h.hosts == nil {
			return errMoveHost
		}
		if _, ok := h.hosts.dir.Get(to); !ok {
			return errMoveHost
		}
	}
	return h.moves.StartReview(moves.Move{Stack: stack.Name, StackID: stackID(stack), From: moves.Host{ID: from, Name: h.hostName(from)}, To: moves.Host{ID: to, Name: h.hostName(to)}, By: mover(r)})
}

func mover(r *http.Request) moves.Person {
	p := person(r)
	return moves.Person{By: p.By, Name: p.Name, Via: p.Via}
}

func (h *Handler) moveStart(r *http.Request, stack *store.Stack) error {
	return h.moves.Start(r.Context(), moves.StartInput{Stack: stack.Name, Review: r.PostFormValue("review"), Confirm: r.PostFormValue("confirm"), By: mover(r)})
}

func (h *Handler) moveCancel(r *http.Request, stack *store.Stack) error {
	return h.moves.Cancel(stack.Name, r.PostFormValue("move"), r.PostFormValue("confirm"), r.PostFormValue("unasked") != "")
}

func (h *Handler) moveContinue(r *http.Request, stack *store.Stack) error {
	return h.moves.Continue(stack.Name, r.PostFormValue("move"))
}

func (h *Handler) moveReturn(r *http.Request, stack *store.Stack) error {
	return h.moves.Return(r.Context(), stack.Name, r.PostFormValue("move"), r.PostFormValue("confirm"), mover(r))
}

func (h *Handler) moveUnmark(r *http.Request, stack *store.Stack) error {
	return h.moves.Unmark(r.Context(), stack.Name, r.PostFormValue("host"), r.PostFormValue("confirm"))
}

// ---------------------------------------------------------------- views

func (h *Handler) movePanelOf(r *http.Request, stack *store.Stack) movePanelData {
	d := movePanelData{Stack: stack.Name, CSRF: h.csrf(r), GitAuto: h.deploys.AutoDeploys(stack), may: mayOf(r)}
	from, _ := h.deploys.Host(stack)
	d.FromName = h.hostName(from)
	v, err := h.moves.Get(stack.Name, stackID(stack))
	switch {
	case err == nil:
		d.Move = h.moveView(r.Context(), stack, v)
		d.Polls = v.Active() || v.Left
	case !errors.Is(err, moves.ErrNotFound):
		d.Problem = sentence(err.Error()) + "."
		return d
	}
	if d.Polls || !d.CanOwn() {
		return d
	}
	if d.Move == nil || !d.Move.CanReturn {
		d.Choices = h.moveChoices(from)
	}
	if review, ok := h.moves.ReviewOf(stack.Name, stackID(stack)); ok {
		d.Review = h.moveReviewView(r.Context(), stack, review)
		d.Polls = !d.Review.Ready
		if len(d.Choices) == 0 {
			d.Choices = h.moveChoices(from)
		}
		for i := range d.Choices {
			d.Choices[i].Selected = d.Choices[i].ID == review.Move.To.ID
		}
	}
	return d
}

// moveChoices are the hosts a stack on from can move to.
func (h *Handler) moveChoices(from string) (out []targetChoice) {
	if from != hostdeploy.LocalHost && h.deploys.LocalOn() {
		out = append(out, targetChoice{ID: hostdeploy.LocalHost, Name: h.hostName(hostdeploy.LocalHost)})
	}
	if h.hosts != nil {
		for _, host := range h.hosts.dir.List() {
			if host.ID != from {
				out = append(out, targetChoice{ID: host.ID, Name: h.hostName(host.ID)})
			}
		}
	}
	return out
}

func moveCopies(items []moves.Item, working bool) (out []moveCopy) {
	words := map[string]string{"": "", "waiting": "not copied yet", "writing": "being copied", "written": "copied, being compared", "verified": "copied and compared"}
	if !working {
		words["writing"], words["written"] = "not finished", "copied, not compared"
	}
	for _, i := range items {
		c := moveCopy{Kind: i.Kind, Name: i.Name, Size: "size not known", State: words[i.State]}
		if i.Size != nil {
			c.Size = formatBytes(int64(*i.Size))
		}
		out = append(out, c)
	}
	return out
}

// moveTime is a duration in rough words.
func moveTime(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < 90*time.Minute:
		return fmt.Sprintf("%d min", int(d.Round(time.Minute).Minutes()))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}

func (h *Handler) moveReviewView(ctx context.Context, stack *store.Stack, r moves.Review) *moveReviewView {
	v := &moveReviewView{ID: r.ID, Ready: r.Ready(), To: r.Move.To, Measuring: r.Measuring, Copies: moveCopies(r.Move.Items, false)}
	for _, why := range r.Reasons {
		if why.Warning {
			v.Warnings = append(v.Warnings, why)
			continue
		}
		v.Against = append(v.Against, why)
		if why.Code == "stack_moving" {
			for _, host := range []moves.Host{r.Move.From, r.Move.To} {
				if host.Name == why.Host && !slices.Contains(v.Marked, host) {
					v.Marked = append(v.Marked, host)
				}
			}
		}
	}
	switch {
	case len(v.Copies) == 0:
		v.Down = "a minute or two, as nothing is copied"
	case r.Most == 0:
		v.Down = "a time that is not known, as a size is not known"
	case moveTime(r.Least) == moveTime(r.Most):
		v.Down = moveTime(r.Most) + " for the copy"
	default:
		v.Down = moveTime(r.Least) + " to " + moveTime(r.Most) + " for the copy"
	}
	v.Tied = h.tiedToTarget(ctx, stack, false)
	return v
}

// tiedToTarget is what acts by itself on the stack's target and is bound to it:
// with left, what is still bound to an earlier one.
func (h *Handler) tiedToTarget(ctx context.Context, stack *store.Stack, left bool) (out []moveLink) {
	targets, ok := h.webhookDispatcher.(backupTargets)
	if !ok || h.webhooks == nil {
		return nil
	}
	id, now := stackID(stack), targets.BackupTargetID(stack)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	triggers, err := h.webhooks.Triggers(ctx)
	if err != nil {
		return []moveLink{{"Schedules and triggers cannot be read", "/settings/webhooks"}}
	}
	for _, t := range triggers {
		if t.StackID != id || (t.TargetID != now) != left {
			continue
		}
		switch {
		case t.Action == webhooks.ActionBackup:
			out = append(out, moveLink{"The backup schedule", stackPath(stack.Name) + "?tab=backups"})
		case t.Action == webhooks.ActionAutoUpdate:
			out = append(out, moveLink{"The update rule", stackPath(stack.Name)})
		case t.Schedule != nil:
			out = append(out, moveLink{"The schedule " + t.Name, "/settings/webhooks"})
		default:
			out = append(out, moveLink{"The trigger " + t.Name, "/settings/webhooks"})
		}
	}
	if h.runs != nil {
		all, _ := h.runs.List() // the runs page says that they cannot be read
		for _, run := range all {
			if run.Schedule != nil && slices.ContainsFunc(run.Stacks, func(m runs.Member) bool { return m.StackID == id && (m.TargetID != now) == left }) {
				out = append(out, moveLink{"The run " + run.Name, "/runs/" + url.PathEscape(run.ID)})
			}
		}
	}
	return out
}

var moveStepLabels = map[string]string{
	moves.Survey: "Look at the data", moves.Check: "Check the new host", moves.Down: "Take the app down", moves.Mark: "Lock the stack on both hosts",
	moves.Copy: "Copy and compare", moves.Switch: "Change the target", moves.Finish: "Unlock the new host",
}

// moveStateWords are a move's tone and word.
var moveStateWords = map[string][2]string{
	moves.Moving: {"run", "Moving"}, moves.Cancelling: {"run", "Being cancelled"}, moves.Returning: {"run", "Going back to the old copy"},
	moves.Done: {"ok", "Moved"}, moves.Cancelled: {"neutral", "Cancelled"}, moves.Refused: {"err", "Not started"}, moves.Returned: {"neutral", "Back on the old copy"},
}

func (h *Handler) moveView(ctx context.Context, stack *store.Stack, m moves.View) *moveView {
	v := &moveView{View: m, Copies: moveCopies(m.Items, !m.Waits()), CanContinue: m.Waits(), CanCancel: m.Cancellable(), CanReturn: m.Returnable()}
	v.Tone, v.Label = stateWords(moveStateWords, m.State)
	if m.Waits() {
		v.Tone, v.Label = "warn", "Waits for you"
	}
	v.App = moveApp(m)
	v.CanUnasked = m.State == moves.Cancelling && !m.Unasked && (m.Trouble != "" || m.Why != nil)
	if m.State == moves.Moving {
		at := slices.Index(moves.Steps, m.Step)
		for i, step := range moves.Steps {
			v.Steps = append(v.Steps, moveStep{Label: moveStepLabels[step], State: [...]string{"done", "now", "next"}[cmp.Compare(i, at)+1]})
		}
	}
	v.Progress = moveProgress(m)
	if m.State != moves.Done {
		return v
	}
	v.Tied, v.GitOff = h.tiedToTarget(ctx, stack, true), stack.Git != nil && !stack.Git.AutoDeploy
	for _, i := range m.Items {
		if i.Kind == "folder" {
			v.OldFolders = append(v.OldFolders, i.Name)
		} else {
			v.OldVolumes = append(v.OldVolumes, i.Name)
		}
	}
	if m.From.ID == hostdeploy.LocalHost && h.localStackData != "" {
		v.OldLocal = filepath.Join(h.localStackData, stack.Name)
	}
	return v
}

// moveApp says where the app may run, which is never on both hosts.
func moveApp(m moves.View) string {
	from, to := m.From.Name, m.To.Name
	const locked = "The app is down, and neither host starts it."
	switch m.State {
	case moves.Moving:
		switch m.Step {
		case moves.Survey, moves.Check:
			return "The app still runs on " + from + "."
		case moves.Down:
			return "The app is being taken down on " + from + "."
		case moves.Mark:
			return "The app is down, and is being locked on both hosts. " + from + " still has all of the data."
		case moves.Copy:
			return locked + " " + from + " still has all of the data."
		}
		return locked + " The data is on " + to + ", and " + from + " still has its copy."
	case moves.Cancelling:
		return locked + " " + from + " is being unlocked."
	case moves.Returning:
		return "The stack goes back to " + from + ". The app is down, or being taken down on " + to + "."
	case moves.Done:
		return "The stack is on " + to + " with its data. The app starts there once you apply its plan; it cannot start on " + from + "."
	case moves.Cancelled:
		if m.Request == "" && m.DownAt.IsZero() {
			return "The stack stays on " + from + ". Nothing was changed."
		}
		return "The stack stays on " + from + " with its data. The app was taken down there, or is being: start it with Plan."
	case moves.Refused:
		return "Nothing was changed. The stack stays on " + from + "."
	case moves.Returned:
		return "The stack is on " + from + " again, with the data as it was when it was taken down there. Start it with Plan; it cannot start on " + to + "."
	}
	return ""
}

// moveProgress is what the step does now, in one line.
func moveProgress(m moves.View) string {
	switch {
	case m.Waits() || !m.Active() && !m.Left:
		return ""
	case m.Behind != "":
		return "Waits for the move of " + m.Behind + ", as a host takes part in one at a time."
	case m.Trouble != "":
		return sentence(m.Trouble) + ". Brine keeps trying."
	case m.Left:
		return "The copies on " + m.To.Name + " are being deleted."
	case m.Item == "":
		return ""
	case m.Step == moves.Survey:
		return "Reading " + m.Item
	}
	word := "Copying "
	if m.Reading {
		word = "Comparing "
	}
	out := word + m.Item + ": " + formatBytes(int64(m.Bytes))
	for _, i := range m.Items {
		if i.Name == m.Item && i.Size != nil {
			out += " of about " + formatBytes(int64(*i.Size))
		}
	}
	if m.Remaining > 0 {
		out += ", about " + moveTime(m.Remaining) + " left for all of it"
	}
	return out
}

// moveAlert is what the stack's page says while the stack is being moved.
func (h *Handler) moveAlert(stack *store.Stack) *stackAlert {
	a := &stackAlert{ID: "stack-move", Links: []alertAction{{Label: "Open move", Href: stackPath(stack.Name) + "/move"}}}
	switch m, err := h.moveOf(stack); {
	case err != nil:
		a.Level, a.Text = levelUnknown, sentence(err.Error())
	case m != nil && m.Waits():
		a.Level, a.Text = levelWrong, "Its move to "+m.To.Name+" waits for you"
	case m != nil && m.Active():
		a.Level, a.Text, a.At = levelWaiting, "Being moved to "+m.To.Name+". Nothing else is done with it until that has ended.", m.Started
	default:
		return nil
	}
	return a
}

// moveAttention is the item of a stack that is being moved.
func (h *Handler) moveAttention(st *store.Stack, now time.Time) (attentionItem, bool) {
	item := attentionItem{Title: st.Name, Href: stackPath(st.Name) + "/move", Action: "Open move", At: now}
	switch m, err := h.moveOf(st); {
	case err != nil:
		item.Sev, item.Kind, item.Reason = attentionUnknown, "Move not known", sentence(err.Error())+"."
	case m != nil && m.Waits():
		item.Sev, item.Kind, item.Reason = attentionErr, "Move waits for you", sentence(m.Why.Error())+"."
	case m != nil && m.Active():
		item.Sev, item.Kind, item.Reason = attentionWarn, "Moving to another host", "To "+m.To.Name+". Nothing else is done with it until that has ended."
	default:
		return item, false
	}
	return item, true
}

// moveOf is the stack's last move, or nil. A record that cannot be read is an
// error, since its stack is held.
func (h *Handler) moveOf(st *store.Stack) (*moves.View, error) {
	if h.moves == nil {
		return nil, nil
	}
	v, err := h.moves.Get(st.Name, stackID(st))
	if errors.Is(err, moves.ErrNotFound) {
		return nil, nil
	}
	return &v, err
}

// ---------------------------------------------------------------- the API

type moveAPIItem struct {
	Kind      string  `json:"kind"`
	Name      string  `json:"name"`
	SizeBytes *uint64 `json:"size_bytes"`
	State     string  `json:"state,omitempty"`
}

type moveAPIAnswer struct {
	ID               string        `json:"id"`
	State            string        `json:"state"`
	Step             string        `json:"step"`
	WaitsForPerson   bool          `json:"waits_for_person"`
	From             moves.Host    `json:"from"`
	To               moves.Host    `json:"to"`
	StartedAt        time.Time     `json:"started_at"`
	EndedAt          *time.Time    `json:"ended_at,omitempty"`
	Reason           *moves.Reason `json:"reason,omitempty"`
	RequestID        string        `json:"request_id,omitempty"`
	Items            []moveAPIItem `json:"items"`
	RemainingSeconds int64         `json:"remaining_seconds,omitempty"`
	moves.Live
}

// moveAPI is the state of a stack's last move. Only a browser session starts or
// changes one.
func (h *Handler) moveAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.moveAccess(w, r, false)
	if !ok {
		return
	}
	m, err := h.moves.Get(stack.Name, stackID(stack))
	if err != nil {
		hooksReply(w, moveStatus(err), map[string]string{"error": err.Error()})
		return
	}
	out := moveAPIAnswer{ID: m.ID, State: m.State, Step: m.Step, WaitsForPerson: m.Waits(), From: m.From, To: m.To, StartedAt: m.Started, Reason: m.Why,
		RequestID: m.Request, RemainingSeconds: int64(m.Remaining.Seconds()), Items: []moveAPIItem{}, Live: m.Live}
	if !m.Ended.IsZero() {
		out.EndedAt = &m.Ended
	}
	for _, i := range m.Items {
		out.Items = append(out.Items, moveAPIItem{Kind: i.Kind, Name: i.Name, SizeBytes: i.Size, State: i.State})
	}
	hooksReply(w, http.StatusOK, out)
}
