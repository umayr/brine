package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// EnableAgents is startup-only: it gives what agents may do the stacks' hosts
// and variables, and the pages here what they show.
func (h *Handler) EnableAgents(server *agents.Server) {
	server.Deploy = func() *hostdeploy.Service { return h.hostDeploy }
	server.Host = h.deployHost
	server.Variables = h.hostVariables
	h.agents = server
}

// mountAgents registers the pages. A draft's are the owner's, signed in with a
// browser session: accepting one is a person's act.
func (h *Handler) mountAgents(r chi.Router) {
	r.Get("/settings/agents", h.settingsAgents)
	r.Post("/settings/agents", h.saveAgents)
	r.Get("/drafts/{id}", h.draftPage)
	r.Post("/drafts/{id}/review", h.draftFindings)
	r.Post("/drafts/{id}/accept", h.draftAccept)
	r.Post("/drafts/{id}/discard", h.draftDiscard)
}

const maxAgentForm = 16 << 10

// personHere refuses whoever is not an owner in a browser session.
func (h *Handler) personHere(w http.ResponseWriter, r *http.Request) bool {
	if h.agents == nil {
		http.NotFound(w, r)
		return false
	}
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

func (h *Handler) agentSettings(w http.ResponseWriter, r *http.Request, status int, data *agentSettingsData) {
	data.pageData = pageData{Page: "settings"}
	data.BrowserSession = auth.CookieAuthenticated(r)
	if h.agents != nil {
		now, err := h.agents.Settings.Load()
		if err != nil {
			data.Damaged = sentence(err.Error()) + "."
		}
		data.On = now.On
		for _, t := range agents.Tools() {
			data.Tools = append(data.Tools, agentTool{t, now.Has(t.Name)})
		}
		data.Origin = h.agents.Address
	}
	if data.Origin == "" {
		data.Origin, data.Guessed = "http://"+r.Host, true
	}
	if data.BrowserSession {
		data.Password = h.auth.Person(r) == "" || !h.auth.FreshSignIn(r)
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, r, "settings/agents.html", data)
}

func (h *Handler) settingsAgents(w http.ResponseWriter, r *http.Request) {
	h.agentSettings(w, r, http.StatusOK, &agentSettingsData{})
}

// saveAgents switches the MCP server and its tools. Whatever gives an agent more
// than before needs what making a token needs; taking away never does.
func (h *Handler) saveAgents(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentForm)
	if r.ParseForm() != nil {
		h.agentSettings(w, r, http.StatusBadRequest, &agentSettingsData{Error: "The form could not be read. Nothing was changed."})
		return
	}
	now, err := h.agents.Settings.Load()
	next := agents.Settings{On: r.PostForm.Get("on") == "on", Tools: r.PostForm["tool"]}
	more := err != nil || (next.On && !now.On) || slices.ContainsFunc(next.Tools, func(t string) bool { return !now.Has(t) })
	if more {
		if err := h.auth.Confirm(r, r.PostForm.Get("password")); err != nil {
			h.agentSettings(w, r, tokenStatus(err), &agentSettingsData{Error: sentence(err.Error()) + ". Nothing was changed."})
			return
		}
	}
	if err := h.agents.Settings.Save(next); err != nil {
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
	Name string
	Git  bool
}

func (h *Handler) tokenStacks() (out []tokenStack) {
	if h.store == nil {
		return nil
	}
	all, err := h.store.List()
	if err != nil {
		return nil
	}
	for _, st := range all {
		out = append(out, tokenStack{st.Name, st.Git != nil})
	}
	slices.SortFunc(out, func(a, b tokenStack) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// createAgentToken makes a token that only proposes changes.
func (h *Handler) createAgentToken(r *http.Request, name string, life time.Duration) (string, error) {
	p := auth.Proposal{Logs: r.PostFormValue("logs") == "on", New: r.PostFormValue("new_stacks") == "on"}
	for _, stack := range r.PostForm["stack"] {
		st, err := h.store.Get(stack)
		if err != nil {
			return "", auth.ErrProposal
		}
		p.Stacks = append(p.Stacks, auth.BoundStack{Name: st.Name, Made: st.CreatedAt})
	}
	return h.auth.CreateProposeToken(r, r.PostFormValue("password"), name, p, life)
}

// tokenRole is a token's role in words.
func tokenRole(t auth.Token) string {
	if t.Proposal != nil {
		return "agent"
	}
	return t.Role.String()
}

// tokenScope says what a token for an agent is for.
func tokenScope(p *auth.Proposal) string {
	if p == nil {
		return ""
	}
	var parts []string
	for _, s := range p.Stacks {
		parts = append(parts, s.Name)
	}
	if p.New {
		parts = append(parts, "new stacks")
	}
	out := strings.Join(parts, ", ")
	if p.Logs {
		out += "; reads logs"
	}
	return out
}

// ---------------------------------------------------------------- drafts

type draftPageData struct {
	pageData
	Crumbs []Crumb
	ID     string
	// Damaged is a draft that cannot be read, only discarded.
	Damaged bool
	*agents.Review
	Files []draftFile
	// Blocked is why it cannot be accepted; Error is what just failed.
	Blocked, Error string
	Others         []drafts.Ref
}

// draftFile is one file a draft changes. All of it is shown: Text is the whole
// proposed file where there is no line by line difference.
type draftFile struct {
	sourceDiff
	Text   string
	Hidden bool // it holds characters that do not show
}

func (h *Handler) draftPage(w http.ResponseWriter, r *http.Request) {
	h.showDraft(w, r, http.StatusOK, "")
}

func (h *Handler) showDraft(w http.ResponseWriter, r *http.Request, status int, failed string) {
	if !h.personHere(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	data := &draftPageData{pageData: pageData{Page: "stacks", ParentHref: "/attention"}, ID: id, Error: failed}
	review, err := h.agents.Review(r.Context(), id)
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
		data.ParentHref = "/stacks/" + review.Stack
		if review.New {
			data.ParentHref = "/attention"
		}
		data.Files = draftFiles(review.Before, review.After)
		if review.Blocked != nil {
			data.Blocked = draftBlocked(review.Blocked)
		}
		data.Others, _, _ = h.agents.Drafts.Waiting()
		data.Others = slices.DeleteFunc(data.Others, func(d drafts.Ref) bool { return d.ID == id || d.Stack != review.Stack })
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, r, "drafts/review.html", data)
}

// draftBlocked is why a draft cannot be accepted, for a person.
func draftBlocked(err error) string {
	switch {
	case errors.Is(err, agents.ErrSourceChanged):
		return "The stack's files changed since this draft was saved. Below is the difference to them as they are now. Have the agent save it again, or discard it."
	case errors.Is(err, agents.ErrNoStack):
		return "The stack this draft is for is gone."
	case errors.Is(err, agents.ErrGit):
		return "The stack's files come from Git now, so the change belongs in its repository."
	case errors.Is(err, agents.ErrName):
		return "There is a stack of this name already."
	}
	return "The stack cannot be read right now: " + err.Error() + "."
}

func draftFiles(before, after map[string]string) (out []draftFile) {
	raw := func(files map[string]string) map[string][]byte {
		m := make(map[string][]byte, len(files))
		for name, text := range files {
			m[name] = []byte(text)
		}
		return m
	}
	for _, d := range diffSource(raw(before), raw(after), true) {
		if d.Change == "Unchanged" {
			continue
		}
		f := draftFile{sourceDiff: d, Hidden: hidesText(after[d.Path])}
		if d.Unavailable != "" {
			f.Text = after[d.Path]
		}
		out = append(out, f)
	}
	return out
}

// hidesText reports whether text holds what a page does not show, or shows in
// another order than it is read.
func hidesText(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool {
		return r != '\n' && r != '\t' && r != '\r' && r != ' ' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r))
	})
}

type draftFindingsData struct {
	ID, Error string
	*agents.Findings
	Asks                    []draftAsk
	Changes                 []hostChange
	Quiet                   int
	Checks                  []hostCheck
	PlanProblem, PlanDetail string
}

// draftAsk is one thing a draft asks of the host, in words.
type draftAsk struct{ What, Value, Of string }

// draftFindings checks and plans a draft. The page asks for it once it is open.
func (h *Handler) draftFindings(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	audit.Quiet(r.Context())
	data := draftFindingsData{ID: chi.URLParam(r, "id")}
	found, err := h.agents.Findings(r.Context(), data.ID)
	if err != nil {
		audit.Failed(w)
		data.Error = sentence(draftError(err)) + "."
		h.renderPartial(w, r, "draft-findings", data)
		return
	}
	data.Findings = found
	for _, n := range found.Asks {
		data.Asks = append(data.Asks, askOf(n))
	}
	if found.PlanErr != nil {
		why, detail := agents.PlanProblem(found.PlanErr)
		data.PlanProblem, data.PlanDetail = sentence(why)+".", detail
	}
	data.Changes, data.Quiet = draftChanges(found.Plan)
	if found.Plan != nil {
		data.Checks, _, _ = hostChecks(found.Plan.GetChecks().GetItems())
	}
	h.renderPartial(w, r, "draft-findings", data)
}

func draftChanges(plan *agentapi.DeployPlan) (out []hostChange, quiet int) {
	for _, c := range plan.GetChanges() {
		if c.GetVerb() == "none" {
			quiet++
			continue
		}
		ch := hostChange{Verb: c.GetVerb(), Kind: c.GetResource().GetKind(), Name: c.GetResource().GetName(), Service: c.GetResource().GetService(), External: c.GetExternal(), Detail: c.GetDetail()}
		for _, f := range c.GetFields() {
			ch.Fields = append(ch.Fields, hostField{Name: fieldLabel(f.GetName()), Before: f.GetBefore(), After: f.GetAfter(), Redacted: f.GetRedacted()})
		}
		out = append(out, ch)
	}
	return out, quiet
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
}

func askOf(n host.Need) draftAsk {
	what, ok := askWords[n.Kind]
	if !ok {
		what = string(n.Kind)
	}
	return draftAsk{what, n.Value, n.Workload}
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
func (h *Handler) draftAccept(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentForm)
	id := chi.URLParam(r, "id")
	var stack string
	var retained store.SourceCheckpointStatus
	err := h.agents.Accept(r.Context(), id, r.PostFormValue("digest"), auth.By(r.Context()), func(name string) {
		stack, retained = name, checkpoint(name)
	})
	if errors.Is(err, drafts.ErrNotFound) {
		http.Error(w, sentence(err.Error())+". Nothing was changed.", http.StatusNotFound)
		return
	}
	if err != nil {
		h.showDraft(w, r, draftStatus(err), "Not accepted: "+draftError(err)+".")
		return
	}
	audit.NoteTarget(r.Context(), "", stack, "")
	http.Redirect(w, r, checkpointNotice(w, retained, "/stacks/"+stack), http.StatusSeeOther)
}

func (h *Handler) draftDiscard(w http.ResponseWriter, r *http.Request) {
	if !h.personHere(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	next := "/attention"
	if d, err := h.agents.Drafts.Get(id); err == nil {
		audit.NoteTarget(r.Context(), "", d.Stack, "")
		if !d.New {
			if _, err := h.store.Get(d.Stack); err == nil {
				next = "/stacks/" + d.Stack
			}
		}
	}
	if err := h.agents.Drafts.Discard(id); err != nil {
		http.Error(w, sentence(draftError(err))+".", draftStatus(err))
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// waitingDrafts are the drafts for a stack that an owner's page names.
func (h *Handler) waitingDrafts(r *http.Request, stack string) (out []drafts.Ref) {
	if h.agents == nil || !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return nil
	}
	all, _, _ := h.agents.Drafts.Waiting()
	for _, d := range all {
		if d.Stack == stack {
			out = append(out, d)
		}
	}
	return out
}

// draftAttention is one item for each stack with drafts, which opens the newest,
// and one for each draft that cannot be read.
func (h *Handler) draftAttention(r *http.Request, now time.Time) (items []attentionItem) {
	if h.agents == nil || !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return nil
	}
	all, damaged, err := h.agents.Drafts.Waiting()
	if err != nil {
		return []attentionItem{{Sev: attentionUnknown, Title: "Drafts", Kind: "Unavailable", Reason: "Drafts could not be read, so whether any waits is not known.", At: now}}
	}
	at := map[string]int{}
	for _, d := range all {
		if i, ok := at[d.Stack]; ok {
			items[i].Kind = "Drafts to review"
			continue
		}
		at[d.Stack] = len(items)
		items = append(items, attentionItem{Sev: attentionWarn, Title: d.Stack, Kind: "Draft to review", Reason: "Saved by " + d.Author + ". It changes nothing until you accept it.",
			Href: agents.ReviewPath(d.ID), Action: "Review", At: d.Saved, AtLabel: "saved"})
	}
	for _, id := range damaged {
		items = append(items, attentionItem{Sev: attentionUnknown, Title: "Draft", Kind: "Unreadable", Reason: "It can only be discarded.", Href: agents.ReviewPath(id), Action: "Open", At: now})
	}
	return items
}
