package web

// Moving a stack to another host with its data. Package moves leads it; here
// are its pages and its API.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// movePages move a stack to another host with its data.
type movePages struct{ *Handler }

func (h *movePages) routes(r router) {
	r.Get("/stacks/{host}/{name}/move", h.movePage)
	r.Get("/web/stacks/{host}/{name}/move", h.movePanel)
	r.Post("/web/stacks/{host}/{name}/move/review", h.moveAction(h.moveReview))
	r.Post("/web/stacks/{host}/{name}/move/start", h.moveAction(h.moveStart))
	r.Post("/web/stacks/{host}/{name}/move/cancel", h.moveAction(h.moveCancel))
	r.Post("/web/stacks/{host}/{name}/move/continue", h.moveAction(h.moveContinue))
	r.Post("/web/stacks/{host}/{name}/move/return", h.moveAction(h.moveReturn))
	r.Post("/web/stacks/{host}/{name}/move/unmark", h.moveAction(h.moveUnmark))
	r.Get("/api/stacks/{host}/{name}/move", h.moveAPI)
}

func stackID(st *store.Stack) string { return webhooks.StackID(st.ID, st.CreatedAt) }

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
	Ref                   string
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

// moveAccess admits only an owner's browser session, which passed the CSRF check,
// to change a stack's move.
func (h *movePages) moveAccess(w http.ResponseWriter, r *http.Request) (*store.Stack, bool) {
	stack, ok := h.hostAccess(w, r, true)
	if !ok {
		return nil, false
	}
	if !mayOf(r).CanOwn() {
		http.Error(w, "Only an owner can move a stack", http.StatusForbidden)
		return nil, false
	}
	return stack, true
}

// moveRead admits a signed-in account to read a stack's move, and also finds a stack that a move took off
// the host this address names: the page reads itself again while the move that
// changes its address runs. to is then the page's new address. The stack is looked
// up once, since the move may change its host between two looks.
func (h *movePages) moveRead(w http.ResponseWriter, r *http.Request) (stack *store.Stack, to string, ok bool) {
	if !h.hostAdmits(w, r, false) {
		return nil, "", false
	}
	stack, err := h.stackNamed(r)
	if errors.Is(err, store.ErrStackNotFound) {
		if moved := h.movedStack(r); moved != nil {
			return moved, stackHref(h.at(moved)) + "/move", true
		}
	}
	return stack, "", stackFound(w, err)
}

// movedStack is the stack that a move took off the host this address names, or nil.
func (h *movePages) movedStack(r *http.Request) *store.Stack {
	// The address may say the host by its name or its ID.
	was, known := hosts.ByAddressName(h, chi.URLParam(r, "host"))
	stacks, err := h.Stacks.List()
	if err != nil || !known {
		return nil
	}
	was = cmp.Or(was, hostdeploy.LocalHost)
	for _, st := range stacks {
		if st.Name != chi.URLParam(r, "name") {
			continue
		}
		if m, err := h.Moves.Get(st.ID, stackID(st)); err == nil && (m.From.ID == was || m.To.ID == was) {
			return st
		}
	}
	return nil
}

func (h *movePages) movePage(w http.ResponseWriter, r *http.Request) {
	stack, to, ok := h.moveRead(w, r)
	switch {
	case to != "":
		http.Redirect(w, r, to, http.StatusSeeOther)
	case ok:
		h.renderMove(w, r, stack, nil)
	}
}

func (h *movePages) movePanel(w http.ResponseWriter, r *http.Request) {
	stack, to, ok := h.moveRead(w, r)
	switch {
	case to != "":
		w.Header().Set("HX-Redirect", to)
	case ok:
		h.render(w, "stack-move", h.movePanelOf(r, stack))
	}
}

func (h *movePages) renderMove(w http.ResponseWriter, r *http.Request, stack *store.Stack, err error) {
	d := &movePageData{pageData: h.head(r, "stacks").under(stackHref(h.at(stack))).showing(h.at(stack), stack.ID), Panel: h.movePanelOf(r, stack)}
	if err != nil {
		d.Error = h.moveProblem(err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(moveStatus(err))
	}
	h.render(w, "stacks/move.html", d)
}

// moveAction serves a form of the page: it goes back to the page, which says why
// when nothing was done.
func (h *movePages) moveAction(do func(*http.Request, *store.Stack) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stack, ok := h.moveAccess(w, r)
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
		http.Redirect(w, r, stackHref(h.at(stack))+"/move", http.StatusSeeOther)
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
func (h *movePages) moveProblem(err error) string {
	if exists := (*store.ExistsError)(nil); errors.As(err, &exists) {
		return "That host already has a stack named " + exists.Name + "."
	}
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

func (h *movePages) moveReview(r *http.Request, stack *store.Stack) error {
	from, ok := h.Deploys.Host(stack)
	if !ok {
		return hostdeploy.ErrNotDeployable
	}
	to := r.PostFormValue("host")
	if to != hostdeploy.LocalHost {
		if h.fleet == nil {
			return errMoveHost
		}
		if _, ok := h.fleet.dir.Get(to); !ok {
			return errMoveHost
		}
	}
	return h.Moves.StartReview(moves.Move{Stack: stack.ID, Name: stack.Name, Identity: stackID(stack), From: moves.Host{ID: from, Name: h.hostName(from)}, To: moves.Host{ID: to, Name: h.hostName(to)}, By: mover(r)})
}

func mover(r *http.Request) moves.Person {
	p := person(r)
	return moves.Person{By: p.By, Name: p.Name, Via: p.Via}
}

func (h *movePages) moveStart(r *http.Request, stack *store.Stack) error {
	return h.Moves.Start(r.Context(), moves.StartInput{Stack: stack.ID, Review: r.PostFormValue("review"), Confirm: r.PostFormValue("confirm"), By: mover(r)})
}

func (h *movePages) moveCancel(r *http.Request, stack *store.Stack) error {
	return h.Moves.Cancel(stack.ID, r.PostFormValue("move"), r.PostFormValue("confirm"), r.PostFormValue("unasked") != "")
}

func (h *movePages) moveContinue(r *http.Request, stack *store.Stack) error {
	return h.Moves.Continue(stack.ID, r.PostFormValue("move"))
}

func (h *movePages) moveReturn(r *http.Request, stack *store.Stack) error {
	return h.Moves.Return(r.Context(), stack.ID, r.PostFormValue("move"), r.PostFormValue("confirm"), mover(r))
}

func (h *movePages) moveUnmark(r *http.Request, stack *store.Stack) error {
	return h.Moves.Unmark(r.Context(), stack.ID, stack.Name, r.PostFormValue("host"), r.PostFormValue("confirm"))
}

// ---------------------------------------------------------------- views

func (h *movePages) movePanelOf(r *http.Request, stack *store.Stack) movePanelData {
	d := movePanelData{Stack: stack.Name, Ref: h.at(stack), CSRF: h.csrf(r), GitAuto: h.Deploys.AutoDeploys(stack), may: mayOf(r)}
	from, _ := h.Deploys.Host(stack)
	d.FromName = h.hostName(from)
	v, err := h.Moves.Get(stack.ID, stackID(stack))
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
	if review, ok := h.Moves.ReviewOf(stack.ID, stackID(stack)); ok {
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
func (h *movePages) moveChoices(from string) (out []targetChoice) {
	if from != hostdeploy.LocalHost && h.Deploys.LocalOn() {
		out = append(out, targetChoice{ID: hostdeploy.LocalHost, Name: h.hostName(hostdeploy.LocalHost)})
	}
	if h.fleet != nil {
		for _, host := range h.fleet.dir.List() {
			if host.ID != from {
				out = append(out, targetChoice{ID: host.ID, Name: h.hostName(host.ID)})
			}
		}
	}
	return out
}

func moveCopies(items []moves.Item, working bool) (out []moveCopy) {
	words := map[string]string{"": "", host.MoveWaiting: "not copied yet", host.MoveWriting: "being copied", host.MoveWritten: "copied, being compared", host.MoveVerified: "copied and compared"}
	if !working {
		words[host.MoveWriting], words[host.MoveWritten] = "not finished", "copied, not compared"
	}
	for _, i := range items {
		c := moveCopy{Kind: i.Kind, Name: i.Name, Size: "size unknown", State: words[i.State]}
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

func (h *movePages) moveReviewView(ctx context.Context, stack *store.Stack, r moves.Review) *moveReviewView {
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
func (h *movePages) tiedToTarget(ctx context.Context, stack *store.Stack, left bool) (out []moveLink) {
	targets, ok := h.Triggers.(backupTargets)
	if !ok || h.Webhooks == nil {
		return nil
	}
	id, now := stackID(stack), targets.BackupTargetID(stack)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	triggers, err := h.Webhooks.Triggers(ctx)
	if err != nil {
		return []moveLink{{"Schedules and triggers cannot be read", "/settings/webhooks"}}
	}
	for _, t := range triggers {
		if t.StackID != id || (t.TargetID != now) != left {
			continue
		}
		switch {
		case t.Action == webhooks.ActionBackup:
			out = append(out, moveLink{"The backup schedule", stackHref(h.at(stack)) + "?tab=backups"})
		case t.Action == webhooks.ActionAutoUpdate:
			out = append(out, moveLink{"The update rule", stackHref(h.at(stack))})
		case t.Schedule != nil:
			out = append(out, moveLink{"The schedule " + t.Name, "/settings/webhooks"})
		default:
			out = append(out, moveLink{"The trigger " + t.Name, "/settings/webhooks"})
		}
	}
	all, _ := h.Runs.List() // the runs page says that they cannot be read
	for _, run := range all {
		if run.Schedule != nil && slices.ContainsFunc(run.Stacks, func(m runs.Member) bool { return m.Identity == id && (m.TargetID != now) == left }) {
			out = append(out, moveLink{"The run " + run.Name, "/runs/" + url.PathEscape(run.ID)})
		}
	}
	return out
}

var moveStepLabels = map[moves.Step]string{
	moves.Survey: "Look at the data", moves.Check: "Check the new host", moves.Down: "Take the app down", moves.Mark: "Lock the stack on both hosts",
	moves.Copy: "Copy and compare", moves.Switch: "Change the target", moves.Finish: "Unlock the new host",
}

// moveStateWords are a move's tone and word.
var moveStateWords = map[moves.State][2]string{
	moves.Moving: {"run", "Moving"}, moves.Cancelling: {"run", "Being cancelled"}, moves.Returning: {"run", "Going back to the old copy"},
	moves.Done: {"ok", "Moved"}, moves.Cancelled: {"neutral", "Cancelled"}, moves.Refused: {"err", "Not started"}, moves.Returned: {"neutral", "Back on the old copy"},
}

func (h *movePages) moveView(ctx context.Context, stack *store.Stack, m moves.View) *moveView {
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
	if m.From.ID == hostdeploy.LocalHost && h.LocalData != "" {
		v.OldLocal = filepath.Join(h.LocalData, stack.Name)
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
	var out strings.Builder
	out.WriteString(word + m.Item + ": " + formatBytes(int64(m.Bytes)))
	for _, i := range m.Items {
		if i.Name == m.Item && i.Size != nil {
			out.WriteString(" of about " + formatBytes(int64(*i.Size)))
		}
	}
	if m.Remaining > 0 {
		out.WriteString(", about " + moveTime(m.Remaining) + " left for all of it")
	}
	return out.String()
}

// moveAlert is what the stack's page says while the stack is being moved.
func (h *movePages) moveAlert(stack *store.Stack) *stackAlert {
	a := &stackAlert{ID: "stack-move", Links: []alertAction{{Label: "Open move", Href: stackHref(h.at(stack)) + "/move"}}}
	switch m, err := h.moveOf(stack); {
	case err != nil:
		a.Level, a.Text, a.Why = levelUnknown, "Move not readable", sentence(err.Error())
	case m != nil && m.Waits():
		a.Level, a.Text = levelWrong, "Move to "+m.To.Name+" waits for you"
	case m != nil && m.Active():
		a.Level, a.Text, a.Why, a.At = levelRunning, "Moving to "+m.To.Name, "Nothing else is done with it until that has ended.", m.Started
	default:
		return nil
	}
	return a
}

// moveAttention is the item of a stack that is being moved.
func (h *movePages) moveAttention(st *store.Stack, now time.Time) (attentionItem, bool) {
	item := attentionItem{Title: h.label(st), Href: stackHref(h.at(st)) + "/move", Action: "Open move", At: now}
	switch m, err := h.moveOf(st); {
	case err != nil:
		item.Sev, item.Kind, item.Reason = attentionUnknown, "Move outcome unknown", sentence(err.Error())+"."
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
func (h *movePages) moveOf(st *store.Stack) (*moves.View, error) {
	v, err := h.Moves.Get(st.ID, stackID(st))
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
	State            moves.State   `json:"state"`
	Step             moves.Step    `json:"step"`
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
func (h *movePages) moveAPI(w http.ResponseWriter, r *http.Request) {
	// A program that asks how a move goes keeps asking at the address it
	// started with, which the move itself changes.
	stack, _, ok := h.moveRead(w, r)
	if !ok {
		return
	}
	m, err := h.Moves.Get(stack.ID, stackID(stack))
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
