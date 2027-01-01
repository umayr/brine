package web

import (
	"cmp"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/store"
)

// What a person whose line lets them propose has on a stack: the editor on its
// Compose tab, and their own draft. Drafts of others are never theirs to see.

// maxProposeForm holds a draft's files as a form sends them.
const maxProposeForm = 3*drafts.MaxBytes + 64<<10

// filePrefix starts the form's name of a file's text.
const filePrefix = "file:"

type proposeView struct {
	Ref string // the stack's "host/name"
	// Saves is set for a person who saves the files: they are offered no editor
	// here, and only have the proposal they made before.
	Saves bool
	// Problem says why there is no editor.
	Problem string
	// Base names the files the editor was filled from.
	Base, Note string
	Files      []proposeFile
	// Mine is their open draft, or nil.
	Mine *proposeMine
	// Outdated is an open proposal made before the stack's files changed, and
	// Since what it changes of the files as they are now.
	Outdated bool
	Since    []draftFile
	// Removes is an outdated proposal that could not be put onto the files as
	// they are now: proposed again, it takes back what was saved since.
	Removes bool
}

type proposeFile struct {
	Name, Text string
	// Fixed is shown and not changed here: see [drafts.CheckFiles].
	Binary, Fixed, Entrypoint bool
	// Drafted is a file of their open draft, whose text is the draft's.
	Drafted bool
}

type proposeMine struct {
	// Word is its state: Waiting, or Outdated once the stack's files changed.
	Word, Level string
	Saved       time.Time
}

// proposeView is the editor of a person at Propose, or what is left of an
// earlier proposal for one who now saves the files. It is nil for everyone else
// and for a stack whose files are not Brine's to change.
func (h *accountPages) proposeView(r *http.Request, stack *store.Stack) *proposeView {
	handle, level := auth.ProposingPerson(r.Context(), stack.ID, stack.CreatedAt)
	if level == 0 || stack.Git != nil {
		return nil
	}
	view := &proposeView{Ref: h.at(stack), Saves: level > auth.LevelPropose}
	source, err := h.Agents.PersonSource(r.Context(), stack.ID)
	if err != nil {
		view.Problem = "The files cannot be read"
		return view
	}
	mine, err := h.Agents.OwnDraft(handle, stack)
	if err != nil {
		view.Problem = "Your proposal cannot be read"
		return view
	}
	view.Base = source.Digest
	files := source.Files
	if mine != nil {
		view.Note = mine.Note
		view.Mine = &proposeMine{Word: "Waiting", Level: "waiting", Saved: mine.Saved}
		files = mine.Over(files)
		if mine.Base != source.Digest {
			view.Mine.Word, view.Mine.Level = "Outdated", "unknown"
		}
	}
	if view.Saves {
		if mine == nil {
			return nil
		}
		return view
	}
	if mine != nil && mine.Base != source.Digest {
		merged, ok := h.movedOnto(r.Context(), stack, mine, source.Files)
		if ok {
			files = merged
		}
		view.Outdated, view.Since = true, draftFiles(source.Files, files)
		if !ok {
			// Proposed again over the new base, their text takes back what was
			// changed since. So only a page that shows the difference carries it.
			if draftUnshown(view.Since) != "" {
				view.Base = mine.Base
			} else {
				view.Removes = true
			}
		}
	}
	names := slices.SortedFunc(maps.Keys(files), func(a, b string) int {
		switch source.Entrypoint {
		case a:
			return -1
		case b:
			return 1
		}
		return cmp.Compare(a, b)
	})
	for _, name := range names {
		f := proposeFile{Name: name, Text: files[name], Entrypoint: name == source.Entrypoint,
			Binary: store.IsBinary([]byte(files[name])), Fixed: drafts.CheckFiles(map[string]string{name: ""}) != nil}
		if mine != nil {
			_, f.Drafted = mine.Files[name]
		}
		if f.Binary {
			f.Text = ""
		}
		view.Files = append(view.Files, f)
	}
	return view
}

// proposer is the stack of the address and the person there whose level is from
// propose to most. Everyone else is refused, an owner and every token too.
func (h *accountPages) proposer(w http.ResponseWriter, r *http.Request, most auth.Level) (string, *store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := h.stackAt(w, r)
	if !ok {
		return "", nil, false
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return "", nil, false
	}
	handle, level := auth.ProposingPerson(r.Context(), stack.ID, stack.CreatedAt)
	ok = level != 0 && level <= most
	if !ok && level == 0 && auth.ProposeUnread(r.Context()) {
		http.Error(w, sentence(agents.ErrAccessUnread.Why)+".", agents.ErrAccessUnread.Status)
		return "", nil, false
	}
	if !ok {
		http.Error(w, "Only a person with Propose for this stack, signed in with a browser, can do this.", http.StatusForbidden)
		return "", nil, false
	}
	return handle, stack, true
}

// proposedChange reads the editor's form.
func proposedChange(w http.ResponseWriter, r *http.Request) (agents.Change, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxProposeForm)
	if r.ParseForm() != nil {
		http.Error(w, "What was sent is too large or was cut off. Nothing was proposed.", http.StatusBadRequest)
		return agents.Change{}, false
	}
	change := agents.Change{Files: map[string]string{}, Note: r.PostForm.Get("note"), Base: r.PostForm.Get("base")}
	for field, values := range r.PostForm {
		if name, ok := strings.CutPrefix(field, filePrefix); ok {
			change.Files[name] = values[0]
		}
	}
	return change, true
}

func (h *accountPages) refuseProposal(w http.ResponseWriter, err error) {
	why := "the proposal cannot be read or saved right now"
	if p, ok := errors.AsType[*agents.Problem](err); ok {
		why = p.Why
	}
	h.renderAlert(w, "error", sentence(why)+".")
}

// propose keeps what the person wrote as their draft for the stack.
func (h *accountPages) propose(w http.ResponseWriter, r *http.Request) {
	handle, stack, ok := h.proposer(w, r, auth.LevelPropose)
	if !ok {
		return
	}
	change, ok := proposedChange(w, r)
	if !ok {
		return
	}
	if _, err := h.Agents.ProposeChange(r.Context(), handle, stack.ID, change); err != nil {
		h.refuseProposal(w, err)
		return
	}
	w.Header().Set("HX-Redirect", stackHref(h.at(stack))+"?tab=compose")
}

// proposeCheck says what is wrong with what the person wrote, and keeps nothing.
func (h *accountPages) proposeCheck(w http.ResponseWriter, r *http.Request) {
	handle, stack, ok := h.proposer(w, r, auth.LevelPropose)
	if !ok {
		return
	}
	change, ok := proposedChange(w, r)
	if !ok {
		return
	}
	// kept is the page asking by itself what is wrong with the proposal it shows.
	// Where that cannot be told it gets no answer, and says nothing.
	kept := r.PostForm.Get("kept") != ""
	if kept {
		audit.Quiet(r.Context())
	}
	answer, err := h.Agents.CheckChange(r.Context(), handle, stack.ID, change)
	if err != nil {
		if kept {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.refuseProposal(w, err)
		return
	}
	if answer.Valid {
		h.renderAlert(w, "success", "No problems")
		return
	}
	var problems []foundProblem
	for _, p := range answer.Places {
		problems = append(problems, foundProblem{File: p.File, Line: p.Line, Message: p.Message})
	}
	output := cmp.Or(answer.Detail, answer.Reason)
	if len(problems) == 0 {
		audit.Failed(w)
		problems = []foundProblem{{Message: firstLine(output)}}
	}
	h.render(w, "validation-failed", map[string]any{"Problems": problems, "Output": output})
}

// proposeWithdraw takes the person's own draft back.
func (h *accountPages) proposeWithdraw(w http.ResponseWriter, r *http.Request) {
	handle, stack, ok := h.proposer(w, r, auth.LevelEdit)
	if !ok {
		return
	}
	if err := h.Agents.WithdrawChange(handle, stack.ID, stack.CreatedAt); err != nil {
		h.refuseProposal(w, err)
		return
	}
	w.Header().Set("HX-Redirect", stackHref(h.at(stack))+"?tab=compose")
}
