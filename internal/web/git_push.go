package web

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// A push saves the files of a stack as a save in the browser does, and deploys
// nothing. What a client sends is taken apart from the stack first (see
// history.Receive) and checked; only then, under the stack's lock, are the files
// written and the version recorded. A client is told that it worked after that,
// and of anything else why, with nothing changed. auth.Middleware lets only an
// owner's token reach these pages.

const (
	pushFromGit  = "This stack's files come from a Git repository. Push to that repository instead."
	pushOptions  = "the only push option taken is plan: git push -o plan"
	pushNothing  = "Nothing was changed."
	pushFailed   = "Brine could not take the push. Its log says why"
	pushBusy     = "the stack is busy: push again in a moment"
	pushTooLarge = "the push is larger than 32 MiB"
	pushMissing  = "recorded files of the stack are missing. Restore a version on the History tab of the stack to put it right"
)

// refusedPush is why a push changed nothing: why is what Git shows beside the
// branch, and said are lines for the person.
type refusedPush struct {
	why  string
	said []string
	// kept says that something was changed after all.
	kept bool
}

func (r *refusedPush) Error() string { return r.why }

func refusePush(why string, said ...string) error { return &refusedPush{why: why, said: said} }

// receiveRefs begins a push. Like a fetch, it first keeps what was changed
// outside Brine, so that a push is on top of what the stack is now.
func (h *clonePages) receiveRefs(w http.ResponseWriter, r *http.Request) {
	ctx, done, ok := h.answering(w, r)
	if !ok {
		return
	}
	defer done()
	stack, ok := h.cloned(ctx, w, r, pushFromGit)
	if !ok {
		return
	}
	if stack, ok = h.keepOutside(ctx, w, r, stack.ID, pushFromGit); !ok {
		return
	}
	advertised, err := h.Versions.AdvertiseReceive(ctx, stack, pushProtocol(r))
	if err != nil {
		h.cloneFailed(w, stack, err)
		return
	}
	audit.Quiet(r.Context()) // the push itself is recorded
	w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
	_, _ = io.WriteString(w, pktLine("# service=git-receive-pack\n")+"0000")
	_, _ = w.Write(advertised)
}

// pushProtocol is gitProtocol of a push, which has no version 2.
func pushProtocol(r *http.Request) string {
	if p := gitProtocol(r); p == "version=1" {
		return p
	}
	return ""
}

// receivePack takes a push.
func (h *clonePages) receivePack(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/x-git-receive-pack-request" {
		http.Error(w, cloneSmart, http.StatusUnsupportedMediaType)
		return
	}
	// A client that stops sending holds its place no longer than this.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(cloneTime))
	ctx, done, ok := h.answering(w, r)
	if !ok {
		return
	}
	done = sync.OnceFunc(done)
	defer done()
	// Read whole before any lock is taken.
	body, tooLarge, err := spoolPush(w, r)
	if err != nil {
		http.Error(w, "The request could not be read.", http.StatusBadRequest)
		return
	}
	defer body.Close()
	request, err := history.ReadRequest(bufio.NewReader(body))
	if err == nil {
		_, err = body.Seek(0, io.SeekStart)
	}
	if err != nil {
		http.Error(w, "That is not a request of a push.", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	if len(request.Commands) == 0 {
		audit.Quiet(r.Context()) // Git asks whether it may send a large one
		return
	}

	var answer []byte
	var stack *store.Stack
	if tooLarge {
		err = refusePush(pushTooLarge)
	} else {
		// What was sent is taken also when the client has left.
		take, cancel := httpx.Detached(ctx, cloneTime)
		defer cancel()
		stack, answer, err = h.takePush(take, r, request, body)
	}
	if err != nil {
		refused, ok := errors.AsType[*refusedPush](err)
		if !ok {
			log.Printf("push to %s: %v", chi.URLParam(r, "name"), err)
			refused = &refusedPush{why: pushFailed}
		}
		said := refused.said
		// The record says refused only where nothing was changed, and failed where
		// that is not so or something broke.
		switch {
		case refused.kept || !ok:
			audit.Failed(w)
		default:
			audit.Refused(r.Context())
		}
		if !refused.kept {
			said = append(said, pushNothing)
		}
		_, _ = w.Write(request.Refusal(refused.why, said...))
		return
	}
	if !slices.Contains(request.Options, "plan") {
		_, _ = w.Write(answer)
		return
	}
	// The push is done, and the plan is not one of the clones and pushes that are
	// limited: its place is given up first.
	done()
	// Git's answer is sent at once, and the end of it after the plan, which can
	// take long.
	sending := http.NewResponseController(w)
	_ = sending.SetWriteDeadline(time.Now().Add(h.DeployTimeout + cloneTime))
	before, end := history.SplitAnswer(answer)
	_, _ = w.Write(before)
	_, _ = w.Write(request.Said("Saved. Planning; nothing is deployed."))
	_ = sending.Flush()
	_, _ = w.Write(request.Said(h.planPushed(r, stack.ID)...))
	_, _ = w.Write(end)
}

// spoolPush writes the body of a push, which Git may have gzipped, to a file
// that has no name. Of one that is too large it holds the start, and the rest is
// read and dropped, so that the client hears the answer.
func spoolPush(w http.ResponseWriter, r *http.Request) (f *os.File, tooLarge bool, err error) {
	var in io.Reader = http.MaxBytesReader(w, r.Body, 2*history.MaxPush)
	switch r.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip", "x-gzip":
		if in, err = gzip.NewReader(in); err != nil {
			return nil, false, err
		}
	default:
		return nil, false, errors.New("unknown encoding")
	}
	if f, err = os.CreateTemp("", "brine-push-*"); err != nil {
		return nil, false, err
	}
	var size int64
	if err = os.Remove(f.Name()); err == nil {
		size, err = io.Copy(f, io.LimitReader(in, history.MaxPush+1))
	}
	if err == nil && size > history.MaxPush {
		tooLarge = true
		_, _ = io.Copy(io.Discard, io.LimitReader(in, history.MaxPush))
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	return f, tooLarge, nil
}

// mayNotSave is why the stack's files cannot be saved now, "" when they can.
// What Brine does not evaluate, it also does not take with a push.
func (h *Handler) mayNotSave(ctx context.Context, id store.StackID) string {
	err := h.Deploys.Requests.NotMoving(ctx, id)
	if err == nil {
		err = h.Deploys.Requests.AgentSourceHeld(id)
	}
	if err == nil {
		return ""
	}
	if _, words := hostdeploy.HeldReason(err); words != "" {
		return words
	}
	log.Printf("stack held: %v", err)
	return "whether the stack is held cannot be told"
}

// pushedStack is the workspace stack the address names, as a push finds it.
func (h *clonePages) pushedStack(ctx context.Context, r *http.Request) (*store.Stack, error) {
	stack, err := h.stackNamed(r)
	switch {
	case errors.Is(err, store.ErrStackNotFound):
		return nil, refusePush(auth.NoSuchStack)
	case err != nil:
		log.Printf("push: %v", err)
		return nil, refusePush("the stack cannot be read. Brine's log says why")
	case stack.Git != nil:
		return nil, refusePush(pushFromGit)
	}
	if why := h.mayNotSave(ctx, stack.ID); why != "" {
		return nil, refusePush(why, "Do this in Brine.")
	}
	return stack, nil
}

// takePush saves what request asks, whose body is body, and returns Git's answer
// to it.
func (h *clonePages) takePush(ctx context.Context, r *http.Request, request history.Request, body io.Reader) (*store.Stack, []byte, error) {
	command, why := request.Main()
	if why != "" {
		return nil, nil, refusePush(why)
	}
	for _, option := range request.Options {
		if option != "plan" {
			return nil, nil, refusePush(pushOptions)
		}
	}
	stack, err := h.pushedStack(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	in, err := h.Versions.Receive(ctx, stack, pushProtocol(r), command, body)
	if err != nil {
		return nil, nil, pushError(err)
	}
	defer in.Close()
	files, err := pushedFiles(in)
	if err != nil {
		return nil, nil, err
	}

	// Checked before the lock is taken for the save: evaluating takes its time.
	was, err := h.sourceOf(ctx, stack.ID)
	if err != nil {
		if errors.Is(err, errSourceBusy) {
			return nil, nil, refusePush(pushBusy)
		}
		if h.recordedMissing(stack) {
			return nil, nil, refusePush(pushMissing)
		}
		return nil, nil, err
	}
	if err := store.CheckPushed(stack, was, files); err != nil {
		return nil, nil, refusePush(err.Error())
	}
	entrypoint := stack.EffectiveEntrypoint()
	if in.Changes(entrypoint) {
		if err := h.Agent.Dill().ValidateFiles(ctx, stack.ID, stack.Name, entrypoint, files); err != nil {
			return nil, nil, recipeErrors(err)
		}
	}

	unlock, err := h.lockStack(ctx, stack.ID)
	if err != nil {
		return nil, nil, refusePush(pushBusy)
	}
	defer unlock()
	if stack, err = h.pushedStack(ctx, r); err != nil {
		return nil, nil, err
	}
	// What was changed outside Brine since is a version that the push is behind.
	if _, err := h.Versions.KeepNow(ctx, stack, history.Version{How: history.Outside}); err != nil {
		log.Printf("push to %s: %v", stack.Name, err)
		if h.recordedMissing(stack) {
			return nil, nil, refusePush(pushMissing)
		}
		return nil, nil, refusePush("the files as they are now cannot be kept as a version. The History tab of the stack says why")
	}
	if was, err = h.Stacks.Source(stack.ID); err != nil {
		return nil, nil, err
	}
	if err := store.CheckPushed(stack, was, files); err != nil {
		return nil, nil, refusePush(err.Error())
	}
	by := auth.By(r.Context())
	_, err = h.Versions.Take(ctx, stack, in, by, func(changed map[string]history.File) (func() error, error) {
		// Receiving and checking take their time, and the token may have been
		// ended or Git access turned off since: it is asked again when nothing is
		// left but to save.
		if why := auth.StillMayPush(r.Context()); why != "" {
			return nil, refusePush(why)
		}
		if changed == nil {
			return func() error { return nil }, nil // commits that change no file
		}
		return h.savePushed(stack, by, was, files)
	})
	if err != nil {
		return nil, nil, pushError(err)
	}
	return stack, in.Answer, nil
}

// savePushed writes the files of a push over was, as a save does, with who made
// it. undo puts was back.
func (h *clonePages) savePushed(stack *store.Stack, by string, was, files map[string]string) (undo func() error, err error) {
	record := func() error { return h.Stacks.RecordChange(stack.ID, by) }
	if err := record(); err != nil {
		return nil, refusePush("who is changing the stack could not be saved")
	}
	// Git has taken the objects over since the files were read, and something
	// outside Brine may have written one of them.
	if !h.stillHolds(stack.ID, was) {
		return nil, refusePush(history.ErrBehind.Error())
	}
	if err := h.Stacks.ReplaceFiles(stack.ID, stack.EffectiveEntrypoint(), files); err != nil {
		if errors.Is(err, store.ErrPartlyReplaced) {
			log.Printf("push to %s: %v", stack.Name, err)
			return nil, &refusedPush{why: "only some of the files were saved. Look at them in Brine before you plan", kept: true}
		}
		return nil, refusePush(err.Error())
	}
	again := func() {
		if err := record(); err != nil {
			log.Print("Who changed a stack could not be saved again after the change")
		}
	}
	again()
	return func() error {
		defer again()
		var err error
		switch {
		case !h.stillHolds(stack.ID, files):
			err = errors.New("they were changed outside Brine meanwhile")
		default:
			err = h.Stacks.ReplaceFiles(stack.ID, stack.EffectiveEntrypoint(), was)
		}
		if err == nil {
			return nil
		}
		log.Printf("push to %s: the files could not be put back: %v", stack.Name, err)
		return &refusedPush{why: "no version was recorded, and the files could not be put back. Look at the stack's files in Brine before you plan", kept: true}
	}, nil
}

// stillHolds is whether the stack's source is files. One that cannot be read is
// not.
func (h *clonePages) stillHolds(id store.StackID, files map[string]string) bool {
	now, err := h.Stacks.Source(id)
	return err == nil && maps.Equal(now, files)
}

// recordedMissing is whether the only thing wrong with a stack's source is that
// recorded files are missing.
func (h *Handler) recordedMissing(stack *store.Stack) bool {
	_, _, missing, err := h.Versions.Left(stack)
	return err == nil && len(missing) > 0
}

// errSourceBusy is sourceOf of a stack that is being changed.
var errSourceBusy = errors.New("the stack is busy")

// sourceOf reads the stack's files while nothing changes them.
func (h *Handler) sourceOf(ctx context.Context, id store.StackID) (map[string]string, error) {
	unlock, err := h.holdStack(ctx, id, (*dill.Runner).ReadStackContext)
	if err != nil {
		return nil, errSourceBusy
	}
	defer unlock()
	return h.Stacks.Source(id)
}

// pushedFiles are the files of a push, or why it holds what a stack cannot.
func pushedFiles(in *history.Incoming) (map[string]string, error) {
	for _, item := range in.Items {
		switch item.Mode {
		case "100644":
		case "120000":
			return nil, refusePush(item.Name + " is a link, and a stack keeps only plain files")
		case "160000":
			return nil, refusePush(item.Name + " is a submodule, and a stack keeps only plain files")
		case "100755":
			return nil, refusePush(item.Name+" is executable, which Brine does not keep", "git update-index --chmod=-x takes that away.")
		default:
			return nil, refusePush(item.Name + " has a mode that Brine does not keep")
		}
	}
	// Also in a commit between: it stays in the history, which others clone.
	for _, name := range in.Between {
		if store.LooksSecret(name) {
			return nil, refusePush(store.SecretName(name).Error(), "No commit of a push may hold it.")
		}
	}
	if in.Files == nil {
		return nil, refusePush(store.ErrSourceLimit.Error())
	}
	files := make(map[string]string, len(in.Files))
	for name, f := range in.Files {
		files[name] = string(f.Content)
	}
	return files, nil
}

// pushError is an error of taking a push, as it is told.
func pushError(err error) error {
	if rejected, ok := errors.AsType[*history.Rejected](err); ok {
		return refusePush(rejected.Why, rejected.Said...)
	}
	switch {
	case errors.Is(err, history.ErrBehind):
		return refusePush(history.ErrBehind.Error())
	case errors.Is(err, history.ErrCleared):
		return refusePush(history.ErrCleared.Error())
	case errors.Is(err, history.ErrNoHistory):
		return refusePush(cloneNone)
	}
	return err
}

// recipeErrors is why a recipe is not taken: what Dill says, with the file and
// line of each problem.
func recipeErrors(err error) error {
	var said []string
	if evaluation, ok := errors.AsType[*dill.EvaluatorError](err); ok {
		for _, d := range evaluation.Diagnostics {
			at := d.File
			if d.Line > 0 {
				at += ":" + strconv.Itoa(d.Line)
			}
			said = append(said, strings.TrimPrefix(at+": "+d.Message, ": "))
		}
	}
	if len(said) == 0 {
		said = strings.Split(strings.TrimSpace(err.Error()), "\n")
	}
	return refusePush("the recipe has errors", said[:min(len(said), 20)]...)
}

// planPushed plans the stack as the API does and says what it would change. The
// push has worked whatever becomes of this.
func (h *clonePages) planPushed(r *http.Request, id store.StackID) []string {
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	noPlan := func(why ...string) []string {
		return append([]string{"Your push is saved, but there is no plan: " + why[0]}, why[1:]...)
	}
	unlock, err := h.holdStack(ctx, id, (*dill.Runner).RunStackContext)
	if err != nil {
		return noPlan("the stack is busy.")
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return noPlan("the stack cannot be read.")
	}
	switch {
	case stack.Host == "" && h.Deploys.LocalOff() != "":
		return noPlan(h.Deploys.LocalOff() + ".")
	case !h.Deploys.Ready():
		return noPlan("nothing here can plan it.")
	}
	// The terminal may be a log that others read, and a name in a plan can be made
	// from a variable.
	var variables map[string]string
	if configured := h.Agent.Dill().Variables; configured != nil {
		if variables, err = configured.Effective(id); err != nil {
			return noPlan("the variables cannot be read, so nothing of one is shown.")
		}
	}
	hide := hider(variables)
	out, err := h.Deploys.Plan(ctx, id, "api: "+cmp.Or(auth.Identity(r), "api"), hostdeploy.ActionUp)
	var lines []string
	if err == nil && out.Record != nil {
		lines, err = plannedLines(out.Record, hide)
	}
	if err != nil || out.Record == nil {
		why, detail := agents.PlanProblem(err)
		if detail != "" {
			return noPlan(append([]string{hide(why)}, strings.Split(hide(detail), "\n")...)...)
		}
		return noPlan(hide(why))
	}
	origin := h.Auth.PublicURL()
	if origin == "" {
		origin = "http://" + r.Host
	}
	return append(lines, "Plan: "+strings.TrimRight(origin, "/")+"/stacks/"+h.at(stack)+"?plan=1")
}

// hider takes the values of variables out of a name or a text. As Dill does in
// its own, a value under 4 bytes is not looked for inside other words, which
// would leave nothing to read: it hides only what is all of it.
func hider(variables map[string]string) func(string) string {
	const hidden = "[redacted]"
	var values []string
	short := map[string]bool{}
	for _, value := range variables {
		for _, line := range append(strings.Split(value, "\n"), value) {
			switch line = strings.TrimSpace(line); {
			case len(line) >= 4:
				values = append(values, line)
			case line != "":
				short[line] = true
			}
		}
	}
	// The longest first, so that one holding another goes whole.
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	return func(text string) string {
		if short[text] {
			return hidden
		}
		for _, value := range values {
			text = strings.ReplaceAll(text, value, hidden)
		}
		return text
	}
}

// planChange is what a plan does with one thing, without the values of its
// fields: what a push says of it and a diff answers.
type planChange struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Verb    string `json:"verb"`
	// Restarts are the services that start anew because of it.
	Restarts []string `json:"restarts,omitempty"`
	// of is the change in the plan; nil for a job or a save schedule.
	of *agentapi.PlannedChange
}

// planChanges are all that plan lists, what stays as it is too. Names go through
// hide.
func planChanges(plan *agentapi.DeployPlan, hide func(string) string) []planChange {
	out := []planChange{}
	for _, c := range plan.GetChanges() {
		of, verb := c.GetResource(), c.GetVerb()
		change := planChange{Kind: of.GetKind(), Name: hide(of.GetName()), Service: hide(of.GetService()), Verb: verb, of: c}
		if verb == "recreate" || verb == "restart" {
			restarts := c.GetServices()
			if of.GetKind() == "container" {
				restarts = []string{cmp.Or(of.GetService(), of.GetName())}
			}
			for _, restart := range restarts {
				change.Restarts = append(change.Restarts, hide(restart))
			}
		}
		out = append(out, change)
	}
	for _, c := range jobChanges(plan) {
		out = append(out, planChange{Kind: c.Kind, Name: hide(c.Name), Verb: c.Verb})
	}
	return out
}

// plannedLines is a line for each change of a plan: + for what is made, - for
// what is removed and ~ for the rest, with what restarts. Names go through hide,
// and the values of a change's fields are not said at all.
func plannedLines(rec *hostdeploy.Record, hide func(string) string) ([]string, error) {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, c := range planChanges(plan, hide) {
		mark := "~"
		switch c.Verb {
		case "none", "keep":
			continue
		case "create":
			mark = "+"
		case "remove":
			mark = "-"
		}
		text := fmt.Sprintf("%s %s %s: %s", mark, c.Kind, c.Name, c.Verb)
		if len(c.Restarts) > 0 {
			text += ", restarts " + strings.Join(c.Restarts, ", ")
		}
		lines = append(lines, text)
	}
	if len(lines) == 0 {
		lines = []string{"The plan changes nothing."}
	}
	return lines, nil
}
