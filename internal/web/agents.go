package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/store"
)

const maxAgentForm = 16 << 10

// personHere is ownerHere where agents are on.
func (h *accountPages) personHere(w http.ResponseWriter, r *http.Request) bool {
	return ownerHere(w, r)
}

// ownerHere refuses whoever is not an owner in a browser session.
func ownerHere(w http.ResponseWriter, r *http.Request) bool {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Only an owner, signed in with a browser session, can do this.", http.StatusForbidden)
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	return true
}

// ---------------------------------------------------------------- settings

type agentSettingsData struct {
	pageData
	BrowserSession, On bool
	Tools              []agentTool
	// Damaged is why agents.json cannot be used.
	Damaged, Error, Done string
	Password             bool
	// Origin is Brine's address. Guessed is set when only the browser knows it
	// for sure.
	Origin  string
	Guessed bool
}

type agentTool struct {
	agents.Tool
	On bool
}

func (h *accountPages) agentSettings(w http.ResponseWriter, r *http.Request, status int, data *agentSettingsData) {
	data.pageData = h.head(r, "settings")
	data.BrowserSession = auth.CookieAuthenticated(r)
	now, err := h.Agents.Settings.Load()
	if err != nil {
		data.Damaged = sentence(err.Error()) + "."
	}
	data.On = now.On
	for _, t := range agents.Tools() {
		data.Tools = append(data.Tools, agentTool{t, now.Has(t.Name)})
	}
	data.Origin = h.Agents.Address
	if data.Origin == "" {
		data.Origin, data.Guessed = "http://"+r.Host, true
	}
	if data.BrowserSession {
		data.Password = h.Auth.Person(r) == "" || !h.Auth.FreshSignIn(r)
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "settings/agents.html", data)
}

func (h *accountPages) settingsAgents(w http.ResponseWriter, r *http.Request) {
	h.agentSettings(w, r, http.StatusOK, &agentSettingsData{})
}

// saveAgents switches the MCP server and its tools. Whatever gives an agent more
// than before needs what making a token needs; taking away never does.
func (h *accountPages) saveAgents(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentForm)
	if r.ParseForm() != nil {
		h.agentSettings(w, r, http.StatusBadRequest, &agentSettingsData{Error: "The form could not be read. Nothing was changed."})
		return
	}
	now, err := h.Agents.Settings.Load()
	named, file := map[string][]string{}, h.File.Agents
	if file.Enabled != nil {
		named["on"] = checkbox(now.On)
	}
	if file.Tools != nil {
		named["tool"] = now.Tools
	}
	if !byFile(r.PostForm, named) {
		h.agentSettings(w, r, http.StatusConflict, &agentSettingsData{Error: setByFile})
		return
	}
	next := agents.Settings{On: r.PostForm.Get("on") == "on", Tools: r.PostForm["tool"]}
	if !agents.KnownTools(next.Tools) {
		h.agentSettings(w, r, http.StatusBadRequest, &agentSettingsData{Error: "There is no such tool. Nothing was changed."})
		return
	}
	more := err != nil || (next.On && !now.On) || slices.ContainsFunc(next.Tools, func(t string) bool { return !now.Has(t) })
	if more {
		if err := h.Auth.Confirm(r, r.PostForm.Get("password")); err != nil {
			h.agentSettings(w, r, tokenStatus(err), &agentSettingsData{Error: sentence(err.Error()) + ". Nothing was changed."})
			return
		}
	}
	if err := h.Agents.Settings.Save(next); err != nil {
		h.agentSettings(w, r, http.StatusInternalServerError, &agentSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	audit.NoteObject(r.Context(), agentsSaved(next))
	h.agentSettings(w, r, http.StatusOK, &agentSettingsData{Done: "Saved."})
}

func agentsSaved(s agents.Settings) string {
	if !s.On {
		return "off"
	}
	return "on: " + strings.Join(s.Tools, " ")
}

// ---------------------------------------------------------------- tokens

// tokenStack is a stack a token for an agent can be made for.
type tokenStack struct {
	At, Host string
	Name     string
	Git      bool
}

func (h *accountPages) tokenStacks(ctx context.Context) (out []tokenStack) {
	all, err := h.Stacks.List()
	if err != nil {
		return nil
	}
	for _, st := range theirStacks(ctx, all) {
		link := h.link(st)
		out = append(out, tokenStack{At: link.At, Host: link.Host, Name: link.Name, Git: st.Git != nil})
	}
	slices.SortFunc(out, func(a, b tokenStack) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// createAgentToken makes a token that only proposes changes.
func (h *accountPages) createAgentToken(r *http.Request, name string, life time.Duration) (string, error) {
	p := auth.Proposal{Logs: r.PostFormValue("logs") == "on", Values: r.PostFormValue("values") == "on", New: r.PostFormValue("new_stacks") == "on"}
	var ok bool
	if p.Stacks, ok = h.boundStacks(r.PostForm["stack"]); !ok {
		return "", auth.ErrProposal
	}
	return h.Auth.CreateProposeToken(r, r.PostFormValue("password"), name, p, life)
}

// tokenRole is a token's role in words.
func tokenRole(t auth.Token) string {
	if t.Proposal != nil {
		return "agent"
	}
	if t.Limit != nil {
		return "limited"
	}
	return t.Role.String()
}

// boundNames are what a token's stacks are called now. One that was deleted
// keeps the name it had and says so, as another stack may have that name.
func (h *accountPages) boundNames(stacks []auth.BoundStack) (out []string) {
	for _, s := range stacks {
		name := s.Name
		st, err := h.Stacks.Get(s.Ref())
		switch {
		case err == nil && st.CreatedAt.Equal(s.Made):
			name = h.label(st)
		case err == nil || errors.Is(err, store.ErrStackNotFound):
			name += " (deleted)"
		}
		out = append(out, name)
	}
	return out
}

// tokenScope says what a limited token, or one for an agent, is for.
func (h *accountPages) tokenScope(t auth.Token) string {
	if l := t.Limit; l != nil {
		if l.All {
			return l.Right.String() + ", all stacks"
		}
		return l.Right.String() + ": " + strings.Join(h.boundNames(l.Stacks), ", ")
	}
	p := t.Proposal
	if p == nil {
		return ""
	}
	parts := h.boundNames(p.Stacks)
	if p.New {
		parts = append(parts, "new stacks")
	}
	out := strings.Join(parts, ", ")
	if p.Logs {
		out += "; reads logs"
	}
	if p.Values {
		out += "; reads variables' values"
	}
	return out
}

// ---------------------------------------------------------------- drafts

type draftPageData struct {
	pageData
	Crumbs []Crumb
	ID     string
	// Ref is the "host/name" of the stack a draft changes.
	Ref string
	// Damaged is a draft that cannot be read, only discarded.
	Damaged bool
	*agents.Review
	Files []draftFile
	// Blocked is why it cannot be accepted, and BlockedUnknown says that this
	// is what cannot be told. Error is what just failed.
	Blocked, Error string
	BlockedUnknown bool
	// Warnings are the lines to look at first, and OwnFiles the lines that read
	// one of the stack's own files. They need no check.
	Warnings, OwnFiles []draftWarning
	Others             []drafts.Ref
	// ByPerson is a draft that a person wrote themselves, not an agent.
	ByPerson bool
}

// draftWarning is one place in a draft. Line is 0 for the whole file.
type draftWarning struct {
	What, File string
	Line       int
	Text       string
}

var warningWords = map[string]string{
	drafts.MarkReads:   "Reads something, or has a word that reads",
	drafts.MarkImports: "Imports by an address it does not write out",
	drafts.MarkPlace:   "Can learn the folder it runs in, and act by it",
	drafts.MarkScript:  "Begins with a line that Pkl skips",
	drafts.MarkName:    "Uses the name dill, which may not mean Dill's helpers",
	drafts.MarkFile:    "Reads",
}

func (d *draftPageData) warn(files []draftFile, marks []drafts.Mark) {
	for _, f := range files {
		if f.Hidden {
			d.Warnings = append(d.Warnings, draftWarning{What: "Holds characters that do not show, or that change the order text is shown in", File: f.Path})
		}
	}
	for _, m := range marks {
		w := draftWarning{warningWords[m.Kind], m.File, m.Line, m.Text}
		if m.Kind == drafts.MarkFile {
			d.OwnFiles = append(d.OwnFiles, w)
		} else {
			d.Warnings = append(d.Warnings, w)
		}
	}
}

func (h *accountPages) draftPage(w http.ResponseWriter, r *http.Request) {
	h.showDraft(w, r, http.StatusOK, "")
}

func (h *accountPages) showDraft(w http.ResponseWriter, r *http.Request, status int, failed string) {
	if !h.personHere(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	data := &draftPageData{pageData: h.head(r, "stacks").under("/attention"), ID: id, Error: failed}
	review, err := h.Agents.Review(r.Context(), id)
	switch {
	case errors.Is(err, drafts.ErrDamaged):
		data.Damaged = true
	case errors.Is(err, drafts.ErrNotFound):
		http.Error(w, sentence(drafts.ErrNotFound.Error())+".", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "The draft cannot be read right now.", http.StatusServiceUnavailable)
		return
	default:
		data.Review = review
		_, data.ByPerson = review.Person()
		data.Error = asProposal(data.ByPerson, data.Error)
		data.Ref = h.refOf(review.StackID, review.Host, review.Stack)
		data.ParentHref = stackHref(data.Ref)
		if review.New {
			data.ParentHref = "/attention"
		}
		data.Files = draftFiles(review.Before, review.After)
		if data.Blocked = draftUnshown(data.Files); review.Blocked != nil {
			data.Blocked = asProposal(data.ByPerson, draftBlocked(review.Blocked, data.ByPerson))
			data.BlockedUnknown = errors.Is(review.Blocked, agents.ErrAccessUnread)
		}
		data.warn(data.Files, review.Marks)
		data.Others, _, _ = h.Agents.Waiting()
		data.Others = slices.DeleteFunc(data.Others, func(d drafts.Ref) bool { return d.ID == id || d.StackID != review.StackID || d.Stack != review.Stack })
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "drafts/review.html", data)
}

// asProposal is what is said of a draft, said of a person's proposal.
func asProposal(byPerson bool, said string) string {
	if !byPerson {
		return said
	}
	return strings.NewReplacer(
		"the draft was saved; read the stack again and save the draft anew", "this was proposed",
		"the draft", "the proposal", "The draft", "The proposal", "this draft", "this proposal").Replace(said)
}

// draftWord is what an owner's page calls what waits for them: proposals where
// every one of them is a person's.
func draftWord(refs []drafts.Ref) string {
	if len(refs) > 0 && !slices.ContainsFunc(refs, func(d drafts.Ref) bool { return !d.Person }) {
		return "proposal"
	}
	return "draft"
}

// draftBlocked is why a draft cannot be accepted, for a person.
func draftBlocked(err error, byPerson bool) string {
	switch {
	case errors.Is(err, agents.ErrAccessUnread):
		return "Access cannot be read right now."
	case errors.Is(err, agents.ErrNoLevel):
		return "They no longer have Propose for this stack. Discard it."
	case errors.Is(err, agents.ErrSourceChanged):
		since, again := "this draft was saved", "Have the agent save it again, or discard it."
		if byPerson {
			since, again = "this was proposed", "Have them propose it again, or discard it."
		}
		return "The stack's files changed since " + since + ". Below is the difference to them as they are now. " + again
	case errors.Is(err, agents.ErrNoStack):
		return "The stack this draft is for is gone."
	case errors.Is(err, agents.ErrGit):
		return "The stack's files come from Git now, so the change belongs in its repository."
	case errors.Is(err, agents.ErrName):
		return "There is a stack of this name already."
	}
	return "The stack cannot be read right now: " + err.Error() + "."
}

type draftFindingsData struct {
	ID, Error string
	// Unchecked is why the draft would be accepted without a check, in a few
	// words, and empty after a check that found the recipe valid.
	Unchecked string
	// Digest is that of the draft these are the findings of. The page offers
	// Accept with it; it is empty when the draft is another one by now.
	Digest string
	*agents.Findings
	// ByPerson is as in draftPageData.
	ByPerson                bool
	Asks                    []draftAsk
	Changes                 []hostChange
	Quiet                   int
	Checks                  []hostCheck
	PlanProblem, PlanDetail string
}

// draftAsk is one thing a draft asks of the host, in words.
type draftAsk struct{ What, Value, Of, Login string }

// draftFindings checks and plans a draft. The page asks for it once it is open.
func (h *accountPages) draftFindings(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	audit.Quiet(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentForm)
	data := draftFindingsData{ID: chi.URLParam(r, "id"), Digest: r.PostFormValue("digest")}
	if d, err := h.Agents.Drafts.Get(data.ID); err == nil {
		_, data.ByPerson = d.Person()
	}
	found, err := h.Agents.Findings(r.Context(), data.ID, data.Digest)
	if err != nil {
		audit.Failed(w)
		data.Unchecked = asProposal(data.ByPerson, draftError(err))
		data.Error = sentence(data.Unchecked) + "."
		if errors.Is(err, drafts.ErrChanged) || errors.Is(err, drafts.ErrNotFound) {
			data.Digest = ""
		}
		h.render(w, "draft-findings", data)
		return
	}
	data.Findings = found
	if !found.Valid {
		data.Unchecked = "the stack file is not valid"
	}
	for _, n := range found.Asks {
		ask := askOf(n)
		if n.Kind == host.NeedImage {
			if registry := found.Logins[n.Value]; registry != "" {
				ask.Login = "would pull with your saved login for " + registry
			} else if found.LoginsErr != nil {
				ask.Login = "whether you saved a login for its registry cannot be read"
			}
		}
		data.Asks = append(data.Asks, ask)
	}
	if found.PlanErr != nil {
		why, detail := agents.PlanProblem(found.PlanErr)
		data.PlanProblem, data.PlanDetail = sentence(why)+".", detail
	}
	data.Changes, data.Quiet = draftChanges(found.Plan)
	if found.Plan != nil {
		data.Checks, _, _ = hostChecks(found.Plan.GetChecks().GetItems())
	}
	h.render(w, "draft-findings", data)
}

func draftChanges(plan *agentapi.DeployPlan) (out []hostChange, quiet int) {
	for _, c := range plan.GetChanges() {
		if c.GetVerb() == "none" {
			quiet++
			continue
		}
		ch := hostChange{Verb: c.GetVerb(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), External: c.GetExternal(), Detail: c.GetDetail()}
		for _, f := range c.GetFields() {
			field := hostField{Name: fieldLabel(f.GetName()), Before: f.GetBefore(), After: f.GetAfter(), Redacted: f.GetRedacted()}
			field.sizes(f.GetName())
			ch.Fields = append(ch.Fields, field)
		}
		out = append(out, ch)
	}
	return append(out, jobChanges(plan)...), quiet
}

var askWords = map[host.NeedKind]string{
	host.NeedPrivileged:   "Runs privileged, with full control of the host",
	host.NeedEngineSocket: "Reaches the container engine, with full control of the host",
	host.NeedHostNetwork:  "Uses the host's network",
	host.NeedHostPID:      "Sees the host's processes",
	host.NeedCapability:   "Adds a capability",
	host.NeedDevice:       "Uses a device",
	host.NeedHostFolder:   "Binds a folder or file",
	host.NeedPort:         "Publishes a port",
	host.NeedSecret:       "Reads a secret",
	host.NeedJob:          "Has a job",
	host.NeedHook:         "Runs a job with each deploy",
	host.NeedSnapshot:     "Runs a command on the stack's data",
	host.NeedImage:        "Uses an image",
	host.NeedExternal:     "Uses something that is not only this stack's",
	host.NeedSysctl:       "Sets a kernel parameter",
	host.NeedGroup:        "Joins a group",
	host.NeedNetwork:      "Joins a network",
	host.NeedExtraHost:    "Adds a host name",
}

func askOf(n host.Need) draftAsk {
	what, ok := askWords[n.Kind]
	if !ok {
		what = string(n.Kind)
	}
	return draftAsk{What: what, Value: n.Value, Of: n.Workload}
}

func draftError(err error) string {
	var p *agents.Problem
	switch {
	case errors.As(err, &p):
		return p.Why
	case errors.Is(err, drafts.ErrNotFound), errors.Is(err, drafts.ErrChanged), errors.Is(err, drafts.ErrDamaged):
		return err.Error()
	}
	return "the draft cannot be read or saved right now"
}

func draftStatus(err error) int {
	var p *agents.Problem
	switch {
	case errors.As(err, &p):
		return p.Status
	case errors.Is(err, drafts.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, drafts.ErrChanged):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// draftAccept saves the draft as the stack's source, as the editor saves a file.
// It deploys nothing: the stack's page opens, with its Plan.
func (h *accountPages) draftAccept(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentForm)
	id, digest := chi.URLParam(r, "id"), r.PostFormValue("digest")
	var made store.StackID
	// The log has the owner as who did it, and says whose draft it was.
	if d, err := h.Agents.Drafts.Get(id); err == nil {
		audit.NoteAuthor(r.Context(), d.Author)
	}
	err := h.draftReviewed(r.Context(), id, digest, r.PostFormValue("reviewed"))
	if err == nil {
		err = h.Agents.Accept(r.Context(), id, digest, auth.By(r.Context()), func(saved store.StackID) {
			made = saved
		})
	}
	if errors.Is(err, drafts.ErrNotFound) {
		http.Error(w, sentence(err.Error())+". Nothing was changed.", http.StatusNotFound)
		return
	}
	if err != nil {
		h.showDraft(w, r, draftStatus(err), "Not accepted: "+draftError(err)+".")
		return
	}
	saved, err := h.Stacks.Get(made)
	if err != nil {
		http.Redirect(w, r, "/stacks", http.StatusSeeOther)
		return
	}
	audit.NoteTarget(r.Context(), saved.Host, saved.Name, "")
	http.Redirect(w, r, stackHref(h.at(saved))+"?"+draftAccepted+"=1", http.StatusSeeOther)
}

// draftAccepted in a stack's address has its page lead on to Plan.
const draftAccepted = "accepted"

// draftReviewed refuses to accept what could not be reviewed: a draft whose page
// had no findings of this very draft and did not say that there are none, and
// one that could not be shown whole.
func (h *accountPages) draftReviewed(ctx context.Context, id, digest, reviewed string) error {
	review, err := h.Agents.Review(ctx, id)
	switch {
	case err != nil:
		return err
	case review.Blocked != nil:
		return review.Blocked
	case review.Digest != digest:
		return drafts.ErrChanged
	case reviewed != digest:
		return &agents.Problem{Status: http.StatusConflict, Why: "the page did not show yet what checking this draft found"}
	}
	if why := draftUnshown(draftFiles(review.Before, review.After)); why != "" {
		return &agents.Problem{Status: http.StatusConflict, Why: strings.TrimSuffix(why, ".")}
	}
	return nil
}

func (h *accountPages) draftDiscard(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	next := "/attention"
	if d, err := h.Agents.Drafts.Get(id); err == nil {
		audit.NoteAuthor(r.Context(), d.Author)
		d = h.Agents.Named(d)
		audit.NoteTarget(r.Context(), d.Host, d.Stack, "")
		if !d.New {
			if _, err := h.Stacks.Get(d.StackID); err == nil {
				next = stackHref(h.atOf(d.Host, d.Stack))
			}
		}
	}
	if err := h.Agents.Drafts.Discard(id); err != nil {
		http.Error(w, sentence(draftError(err))+".", draftStatus(err))
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// waitingDrafts are the drafts for a stack that an owner's page names.
func (h *accountPages) waitingDrafts(r *http.Request, stack store.StackID) (out []drafts.Ref) {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return nil
	}
	all, _, _ := h.Agents.Waiting()
	for _, d := range all {
		if d.StackID == stack {
			out = append(out, d)
		}
	}
	return out
}

// draftAttention is one item for each stack with drafts, which opens the newest,
// and one for each draft that cannot be read.
func (h *accountPages) draftAttention(now time.Time) (items []attentionItem) {
	all, damaged, err := h.Agents.Waiting()
	if err != nil {
		return []attentionItem{{Sev: attentionUnknown, Title: "Drafts", Kind: "Unavailable", Reason: "Drafts could not be read, so whether any waits is not known.", At: now,
			code: findings.DraftsUnavailable, about: findings.Subject{Name: "Drafts"}, sinceIs: findings.Judged}}
	}
	type key struct {
		id         store.StackID
		name, host string // of a new stack, which has no ID yet
	}
	at, waiting := map[key]int{}, map[key][]drafts.Ref{}
	for _, d := range all {
		of := key{d.StackID, d.Stack, d.Host}
		// A person who proposes again replaces their draft under its ID, and it
		// is another thing to look at.
		occurrence := d.ID
		if d.Person {
			occurrence += " " + d.Saved.Format(time.RFC3339Nano)
		}
		waiting[of] = append(waiting[of], d)
		if i, ok := at[of]; ok {
			items[i].Kind = sentence(draftWord(waiting[of])) + "s to review"
			items[i].occurrence = append(items[i].occurrence, occurrence)
			continue
		}
		at[of] = len(items)
		about := findings.Subject{Name: d.Stack, StackName: d.Stack, StackID: d.StackID}
		if d.StackID != "" {
			about.Stack = h.atOf(d.Host, d.Stack)
		}
		items = append(items, attentionItem{Sev: attentionWarn, Title: h.label(&store.Stack{Name: d.Stack, Host: d.Host}), Kind: sentence(draftWord(waiting[of])) + " to review", Reason: "Saved by " + personName(d.Author) + ". It changes nothing until you accept it.",
			Href: agents.ReviewPath(d.ID), Action: "Review", At: d.Saved, AtLabel: "saved", code: findings.DraftWaiting, about: about, sinceIs: findings.Happened, occurrence: []string{occurrence}})
	}
	for _, id := range damaged {
		items = append(items, attentionItem{Sev: attentionUnknown, Title: "Draft", Kind: "Unreadable", Reason: "It can only be discarded.", Href: agents.ReviewPath(id), Action: "Open", At: now,
			code: findings.DraftUnreadable, about: findings.Subject{Name: "Draft"}, sinceIs: findings.Judged, occurrence: []string{id}})
	}
	return items
}
