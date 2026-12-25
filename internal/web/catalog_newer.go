package web

// A stack made from a catalog's app is offered that app's newer recipe: what the
// app changed is merged onto the stack's own file, a person reviews the result,
// and accepting it is an ordinary edit. Nothing is deployed, fetched or
// evaluated here.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// How a stack stands to the app it was made from.
const (
	recipeNone    = "none"        // made from no app
	recipeGone    = "unavailable" // the app or its catalog is not there
	recipeSame    = "current"
	recipeNewer   = "newer"
	recipeSkipped = "skipped"
	recipeUnknown = "unknown"
)

type stackRecipe struct {
	State string
	Tie   catalog.Tie
	App   catalog.App
	Shelf catalogShelf
}

// From is the repository of an added catalog, and empty for Brine's own.
func (s stackRecipe) From() string {
	if s.Shelf.Source == nil {
		return ""
	}
	return s.Shelf.Where()
}

// offered reports whether there is a recipe to review, skipped or not.
func (s stackRecipe) offered() bool { return s.State == recipeNewer || s.State == recipeSkipped }

// recipeOf reads what is kept with the stack and what its catalog has now.
func (h *Handler) recipeOf(stack *store.Stack) (out stackRecipe) {
	out.State = recipeNone
	if h.catalogSources == nil {
		return out
	}
	tie, ok, err := h.catalogSources.Tie(stack.Name, stack.CreatedAt)
	if err != nil {
		out.State = recipeUnknown
		return out
	}
	if !ok {
		return out
	}
	out.Tie = tie
	out.Shelf, err = h.catalogShelfOf(tie.Source)
	if errors.Is(err, catalog.ErrSourceNotFound) {
		out.State = recipeGone
		return out
	}
	if err != nil {
		out.State = recipeUnknown
		return out
	}
	i := slices.IndexFunc(out.Shelf.Apps, func(a catalog.App) bool { return a.ID == tie.App })
	if i < 0 {
		out.State = recipeGone
		return out
	}
	out.App = out.Shelf.Apps[i]
	switch {
	case !tie.Differs(out.App):
		out.State = recipeSame
	case tie.Skipped == out.App.Digest():
		out.State = recipeSkipped
	default:
		out.State = recipeNewer
	}
	return out
}

// recipeMerge is what taking the newer recipe would be for the stack as it is.
type recipeMerge struct {
	File  string // the entrypoint
	Mine  string // what it holds
	Parts []git.Part
	// Asked are the inputs the form asks, and Kept the labels of new ones
	// whose value the stack has already.
	Asked []catalog.Input
	Kept  []string
	// Seen names what was merged and asked, so that nothing is accepted that
	// was made of other things.
	Seen string
}

func (m recipeMerge) conflicts() (n int) {
	for _, p := range m.Parts {
		if p.Conflict {
			n++
		}
	}
	return n
}

// result is the merged file with each conflict's side as choose says, "mine" or
// "theirs". It is false when one is not chosen.
func (m recipeMerge) result(choose func(int) string) (string, bool) {
	var out strings.Builder
	n := 0
	for _, p := range m.Parts {
		if !p.Conflict {
			out.WriteString(p.Text)
			continue
		}
		switch choose(n) {
		case "mine":
			out.WriteString(p.Mine)
		case "theirs":
			out.WriteString(p.Theirs)
		default:
			return "", false
		}
		n++
	}
	return out.String(), true
}

// mergeRecipe merges, or says why this stack cannot take the recipe.
func (h *Handler) mergeRecipe(ctx context.Context, stack *store.Stack, s stackRecipe) (m recipeMerge, refused string) {
	refuse := func(why string) (recipeMerge, string) { return recipeMerge{}, why }
	if stack.Git != nil {
		return refuse("This stack is from Git now, so it takes no recipe from the catalog.")
	}
	held, err := h.store.AgentUnseen(stack.Name)
	switch {
	case err != nil:
		return refuse("Whether an agent wrote this stack's source cannot be read.")
	case held:
		return refuse("An agent wrote source of this stack that nobody has applied yet. Plan and apply it first.")
	}
	m.File = stack.EffectiveEntrypoint()
	m.Mine, err = h.editorReadFile(stack.Name, m.File)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuse("The stack's entrypoint " + m.File + " is gone.")
	case err != nil:
		return refuse("The stack's entrypoint " + m.File + " cannot be read.")
	case store.IsBinary([]byte(m.Mine)) || len(m.Mine) > maxReviewBytes:
		return refuse("The stack's entrypoint " + m.File + " is not text that can be shown.")
	}
	if h.variableModeDisabled() || h.agent.Dill().Variables == nil {
		return refuse("Variables are unavailable.")
	}
	global, own, err := h.agent.Dill().Variables.Snapshot(stack.Name)
	if err != nil {
		return refuse("The stack's variables cannot be read.")
	}
	var secrets map[string]bool
	for _, in := range s.App.Inputs {
		i := slices.IndexFunc(s.Tie.Inputs, func(was catalog.Input) bool { return was.Variable == in.Variable && was.Secret == in.Secret })
		if i >= 0 && (s.Tie.Inputs[i].Required || !in.Required) {
			continue
		}
		set := false
		if in.Secret == "" {
			set = own[in.Variable] != "" || global[in.Variable] != ""
		} else {
			if secrets == nil {
				if secrets, err = h.secretsWritten(stack.Name); err != nil {
					return refuse("The stack's secrets cannot be read.")
				}
			}
			set = secrets[in.Secret]
		}
		if set {
			m.Kept = append(m.Kept, in.Label)
		} else {
			m.Asked = append(m.Asked, in)
		}
	}
	m.Parts, err = h.git.Merge(ctx, pkl.WithStackName(s.Tie.Recipe, stack.Name), m.Mine, pkl.WithStackName(s.App.Recipe, stack.Name))
	if err != nil {
		return refuse(err.Error() + ".")
	}
	seen, _ := json.Marshal([]any{m.File, m.Mine, s.Tie.Recipe, s.App.Digest(), m.Asked}) // cannot fail
	m.Seen = store.ContentHash(seen)
	return m, ""
}

// secretsWritten names the secrets the stack has a value for.
func (h *Handler) secretsWritten(name string) (map[string]bool, error) {
	out := map[string]bool{}
	if h.secrets == nil {
		return out, nil
	}
	snapshot, err := h.secrets.Store.Load(name)
	for secret := range snapshot.Bindings {
		out[secret] = true
	}
	return out, err
}

// ---------------------------------------------------------------- the page

type recipeConflict struct {
	N, Number    int // N counts from 0, Number from 1
	Mine, Theirs string
	Chosen       string
}

type recipeAsked struct {
	Input catalog.Input
	Value string
}

type recipePageData struct {
	pageData
	Stack, AppName, From string
	// Note is what just happened, and Refused why nothing can be taken.
	Note, Refused string
	Problems      []string
	// Conflicts are to be chosen before Result is shown.
	Conflicts []recipeConflict
	Met       int
	Result    string
	Files     []draftFile
	Blocked   string
	Hidden    bool // the app's recipe holds characters that do not show
	Asked     []recipeAsked
	Kept      []string
	// Seen and Shown name what was merged, and the result whose difference is
	// on the page. Recipe names the catalog's recipe, to skip it.
	Seen, Shown, Recipe string
}

const maxRecipeForm = 3*maxReviewBytes + 30*typedSecretBody

func (h *Handler) mountNewerRecipes(r chi.Router) {
	r.Get("/stacks/{name}/recipe", h.recipePage)
	r.Post("/stacks/{name}/recipe", h.recipePreview)
	r.Post("/stacks/{name}/recipe/accept", h.recipeAccept)
	r.Post("/stacks/{name}/recipe/skip", h.recipeSkip)
}

// recipeRequest holds the stack and reads how it stands. done releases it.
func (h *Handler) recipeRequest(w http.ResponseWriter, r *http.Request) (stack *store.Stack, s stackRecipe, done func(), ok bool) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return nil, s, nil, false
	}
	stack, err := h.store.Get(name)
	if err != nil {
		unlock()
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return nil, s, nil, false
	}
	return stack, h.recipeOf(stack), unlock, true
}

// recipeForm reads a posted form of the page.
func recipeForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRecipeForm)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		http.Error(w, "Invalid or oversized form. Nothing was changed.", http.StatusBadRequest)
		return false
	}
	return true
}

func (h *Handler) recipePage(w http.ResponseWriter, r *http.Request) {
	stack, s, done, ok := h.recipeRequest(w, r)
	if !ok {
		return
	}
	defer done()
	h.showRecipe(w, r, http.StatusOK, stack, s, recipeShow{})
}

// recipeShow is what of the posted form a page is drawn with.
type recipeShow struct {
	note     string
	problems []string
	// result is the person's text of the merged file, when there is one.
	result *string
}

// postedResult is the text of the file as the form has it, a browser's newlines
// made plain.
func postedResult(r *http.Request) *string {
	if !r.PostForm.Has("file") {
		return nil
	}
	text := git.Lines(r.PostForm.Get("file"))
	return &text
}

func (h *Handler) showRecipe(w http.ResponseWriter, r *http.Request, status int, stack *store.Stack, s stackRecipe, show recipeShow) {
	d := &recipePageData{pageData: pageData{Page: "stacks", ParentHref: "/stacks/" + stack.Name}, Stack: stack.Name,
		AppName: s.App.Name, From: s.From(), Note: show.note, Problems: show.problems}
	var m recipeMerge
	signedIn := auth.CookieAuthenticated(r)
	switch {
	case !signedIn:
		d.Refused = "Sign in with a browser session to take a newer recipe."
	case s.offered():
		m, d.Refused = h.mergeRecipe(r.Context(), stack, s)
	case s.State == recipeSame:
		d.Refused = "The stack has the catalog's recipe."
	case s.State == recipeNone:
		d.Refused = "This stack was not made from a catalog app."
	case s.State == recipeGone:
		d.Refused = "The app is no longer in its catalog."
	default:
		d.Refused = "What the catalog has cannot be read right now."
	}
	if signedIn && s.offered() {
		d.Recipe = s.App.Digest()
	}
	if d.Refused == "" {
		d.Seen, d.Kept, d.Met = m.Seen, m.Kept, m.conflicts()
		d.Hidden = hidesText(s.App.Recipe)
		// A choice is only of the merge it was made of.
		chosen := func(n int) string {
			if r.PostForm.Get("seen") != m.Seen {
				return ""
			}
			return r.PostForm.Get("choice_" + strconv.Itoa(n))
		}
		result, complete := m.result(chosen)
		if show.result != nil {
			result, complete = *show.result, true
		}
		if complete {
			d.Result, d.Shown = result, store.ContentHash([]byte(result))
			before := map[string]string{m.File: m.Mine}
			after := map[string]string{m.File: result}
			if git.Lines(m.Mine) == result {
				before, after = nil, nil
			}
			d.Files = draftFiles(before, after)
			d.Blocked = draftUnshown(d.Files)
			for _, in := range m.Asked {
				value := in.Default
				if r.PostForm.Has("input_" + in.Name) {
					value = r.PostForm.Get("input_" + in.Name)
				}
				if in.Secret != "" {
					value = ""
				}
				d.Asked = append(d.Asked, recipeAsked{in, value})
			}
		} else {
			for _, p := range m.Parts {
				if p.Conflict {
					d.Conflicts = append(d.Conflicts, recipeConflict{len(d.Conflicts), len(d.Conflicts) + 1, p.Mine, p.Theirs, chosen(len(d.Conflicts))})
				}
			}
		}
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, r, "catalog/newer.html", d)
}

// recipePreview shows the difference for the choices made, or for the person's
// own text. It changes nothing.
func (h *Handler) recipePreview(w http.ResponseWriter, r *http.Request) {
	stack, s, done, ok := h.recipeRequest(w, r)
	if !ok {
		return
	}
	defer done()
	if !recipeForm(w, r) {
		return
	}
	h.showRecipe(w, r, http.StatusOK, stack, s, recipeShow{result: postedResult(r)})
}

// recipeAccept saves the reviewed file as an ordinary edit, with the new inputs'
// values and secrets, and moves the kept recipe on. It deploys nothing.
func (h *Handler) recipeAccept(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to accept a recipe.", http.StatusForbidden)
		return
	}
	if !recipeForm(w, r) {
		return
	}
	// The session's lease comes before the stack, as for every source save.
	session, release, leased := h.auth.SubmissionLease(r)
	if !leased {
		http.Error(w, "Session unavailable. Nothing was changed.", http.StatusForbidden)
		return
	}
	defer release()
	stack, s, done, ok := h.recipeRequest(w, r)
	if !ok {
		return
	}
	defer done()
	name := stack.Name
	posted := postedResult(r)
	again := func(note string, problems ...string) {
		audit.Failed(w)
		h.showRecipe(w, r, http.StatusConflict, stack, s, recipeShow{note, problems, posted})
	}
	var m recipeMerge
	var refused string
	if s.offered() {
		m, refused = h.mergeRecipe(r.Context(), stack, s)
	}
	switch {
	case !s.offered() || refused != "":
		posted = nil
		again("Nothing was changed.")
		return
	case posted == nil || r.PostForm.Get("seen") != m.Seen:
		posted = nil
		again("The stack or the catalog changed since you looked. Nothing was changed: review it again.")
		return
	case r.PostForm.Get("shown") != store.ContentHash([]byte(*posted)):
		again("This is the difference with your edits. Nothing was changed yet: accept again.")
		return
	}
	file := *posted
	if why := draftUnshown(draftFiles(map[string]string{m.File: m.Mine}, map[string]string{m.File: file})); why != "" {
		again("Nothing was changed.", why)
		return
	}
	app := s.App
	app.Inputs = m.Asked
	// A browser sends CRLF for each newline.
	answers, problems := app.Answer("", func(input string) string { return strings.ReplaceAll(r.PostForm.Get("input_"+input), "\r\n", "\n") }, true)
	if len(problems) > 0 {
		again("Nothing was changed.", problems...)
		return
	}
	defer func() {
		for _, secret := range answers.Secrets {
			clear(secret.Value)
		}
	}()
	// The engine was given when the stack was made.
	delete(answers.Variables, catalog.EngineVariable)
	audit.NoteTarget(r.Context(), stack.Host, name, "")
	if len(answers.Secrets) > 0 {
		target, err := h.catalogHost(r.Context(), stack.Host)
		if err != nil {
			target.NoSecrets = err.Error()
		}
		why := h.noSecrets(target)
		if refusedName := secretsNameRefused(name); refusedName != "" {
			why = ". " + refusedName
		}
		if why != "" {
			again("Nothing was changed.", "This recipe needs new secrets"+why)
			return
		}
	}
	made, ok := h.changing(w, r, name)
	if !ok {
		return
	}
	defer made()
	var checkpoint store.SourceCheckpointStatus
	if file != git.Lines(m.Mine) {
		if err := h.editorWriteFile(name, m.File, file); err != nil {
			again("The recipe was not saved.", "The file could not be saved: "+err.Error())
			return
		}
		if saved, err := h.store.Get(name); err == nil {
			checkpoint = h.checkpointSaved(session, saved, auth.Identity(r))
		} else if h.sourceHistory != nil {
			checkpoint = store.CheckpointUnconfirmed
		}
	}
	authority := func(context.Context) (context.Context, func(), error) { return session, func() {}, nil }
	for _, key := range slices.Sorted(maps.Keys(answers.Variables)) {
		if err := h.agent.Dill().Variables.SetContext(r.Context(), name, key, answers.Variables[key], false, authority); err != nil {
			again("The file is saved, but its variables are not.", key+" could not be saved: "+err.Error()+". Accept again to save them.")
			return
		}
	}
	tie := s.Tie
	tie.Recipe, tie.Inputs, tie.Skipped = s.App.Recipe, s.App.Inputs, ""
	if err := h.catalogSources.SaveTie(name, tie); err != nil {
		log.Printf("recipe of %s: %v", name, err)
		http.Error(w, "The stack was saved, but Brine could not record that it has the new recipe, so it is offered again. Type any new secrets on the Variables tab.", http.StatusInternalServerError)
		return
	}
	audit.NoteObject(r.Context(), name)
	location := "/stacks/" + url.PathEscape(name)
	if unwritten := h.writeSecrets(r, session, name, answers.Secrets); len(unwritten) > 0 {
		location += "?" + url.Values{"secret": unwritten}.Encode()
	}
	http.Redirect(w, r, checkpointNotice(w, checkpoint, location), http.StatusSeeOther)
}

// recipeSkip hides the offer until the catalog's recipe changes again.
func (h *Handler) recipeSkip(w http.ResponseWriter, r *http.Request) {
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to skip a recipe.", http.StatusForbidden)
		return
	}
	if !recipeForm(w, r) {
		return
	}
	stack, s, done, ok := h.recipeRequest(w, r)
	if !ok {
		return
	}
	defer done()
	// Only the recipe that was looked at is skipped.
	if !s.offered() || r.PostForm.Get("recipe") != s.App.Digest() {
		audit.Failed(w)
		h.showRecipe(w, r, http.StatusConflict, stack, s, recipeShow{note: "The catalog changed since you looked. Nothing was skipped."})
		return
	}
	s.Tie.Skipped = s.App.Digest()
	if err := h.catalogSources.SaveTie(stack.Name, s.Tie); err != nil {
		http.Error(w, sentence(err.Error())+".", http.StatusInternalServerError)
		return
	}
	audit.NoteTarget(r.Context(), stack.Host, stack.Name, "")
	http.Redirect(w, r, "/stacks/"+url.PathEscape(stack.Name), http.StatusSeeOther)
}

// ---------------------------------------------------------------- API

type apiRecipe struct {
	// State is none, unavailable, current, newer, skipped or unknown.
	State  string `json:"state"`
	Source string `json:"source,omitempty"`
	From   string `json:"from,omitempty"`
	App    string `json:"app,omitempty"`
	// Refused is why the stack cannot take the newer recipe.
	Refused string `json:"refused,omitempty"`
	// Difference is what accepting would change of File, a line each, begun
	// with " ", "-" or "+". It is absent while Conflicts have to be chosen.
	File       string              `json:"file,omitempty"`
	Difference []string            `json:"difference,omitempty"`
	Conflicts  []apiRecipeConflict `json:"conflicts,omitempty"`
	NewInputs  []catalog.Input     `json:"new_inputs,omitempty"`
}

type apiRecipeConflict struct {
	Stack   string `json:"stack"`
	Catalog string `json:"catalog"`
}

func (h *Handler) apiStackRecipe(w http.ResponseWriter, r *http.Request) {
	stack, s, done, ok := h.recipeRequest(w, r)
	if !ok {
		return
	}
	defer done()
	out := apiRecipe{State: s.State, Source: s.Tie.Source, App: s.Tie.App}
	if s.App.ID != "" {
		out.From = s.Shelf.Where()
	}
	if s.offered() {
		m, refused := h.mergeRecipe(r.Context(), stack, s)
		switch {
		case refused != "":
			out.Refused = refused
		default:
			out.File, out.NewInputs = m.File, m.Asked
			for _, p := range m.Parts {
				if p.Conflict {
					out.Conflicts = append(out.Conflicts, apiRecipeConflict{p.Mine, p.Theirs})
				}
			}
			if result, complete := m.result(func(int) string { return "" }); complete && result != git.Lines(m.Mine) {
				lines, _ := draftLines(m.Mine, result)
				for _, l := range lines {
					out.Difference = append(out.Difference, l.Prefix+l.Text)
				}
			}
		}
	}
	writeCatalogJSON(w, http.StatusOK, out)
}
