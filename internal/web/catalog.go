package web

// The app catalog: choosing an app and answering its form makes an ordinary
// stack. Nothing is deployed. The stack keeps what it was made from, so that a
// newer recipe can be offered: see catalog_newer.go.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

const (
	maxCatalogBody     = 256 << 10
	catalogHostTimeout = 5 * time.Second
)

// catalogShelf is one catalog as it is read now.
type catalogShelf struct {
	// ID is catalog.BuiltinSource or an added source's.
	ID      string
	Source  *catalog.Source // nil for the built-in one
	Apps    []catalog.App
	Broken  []catalog.Broken
	Problem string
}

// Where says whose a catalog is, with no user or password.
func (s catalogShelf) Where() string {
	if s.Source == nil {
		return "Brine"
	}
	return catalogAddress(*s.Source)
}

func catalogAddress(s catalog.Source) string {
	return (&store.GitSource{URL: s.URL}).DisplayURL()
}

// catalogShelves reads every catalog from disk; nothing is fetched or evaluated.
func (h *catalogPages) catalogShelves() (shelves []catalogShelf, unreadable bool) {
	shelves = []catalogShelf{{ID: catalog.BuiltinSource, Apps: catalog.Builtin()}}
	list, err := h.Catalogs.List()
	if err != nil {
		return shelves, true
	}
	for _, source := range list {
		shelf := catalogShelf{ID: source.ID, Source: &source}
		if shelf.Apps, shelf.Broken, err = h.Catalogs.Read(source.ID); err != nil {
			shelf.Problem = err.Error()
		}
		shelves = append(shelves, shelf)
	}
	return shelves, false
}

// catalogShelfOf reads one catalog. ErrSourceNotFound says there is no such
// one; another error says that it cannot be told.
func (h *catalogPages) catalogShelfOf(id string) (catalogShelf, error) {
	shelf := catalogShelf{ID: id}
	if id == catalog.BuiltinSource {
		shelf.Apps = catalog.Builtin()
		return shelf, nil
	}
	list, err := h.Catalogs.List()
	if err != nil {
		return shelf, err
	}
	i := slices.IndexFunc(list, func(c catalog.Source) bool { return c.ID == id })
	if i < 0 {
		return shelf, catalog.ErrSourceNotFound
	}
	shelf.Source = &list[i]
	shelf.Apps, shelf.Broken, err = h.Catalogs.Read(id)
	return shelf, err
}

// catalogApp finds one app, and the catalog it is from.
func (h *catalogPages) catalogApp(sourceID, appID string) (catalog.App, catalogShelf, error) {
	shelf, err := h.catalogShelfOf(sourceID)
	if err == nil {
		if i := slices.IndexFunc(shelf.Apps, func(a catalog.App) bool { return a.ID == appID }); i >= 0 {
			return shelf.Apps[i], shelf, nil
		}
	}
	return catalog.App{}, catalogShelf{}, catalog.ErrAppNotFound
}

// catalogTarget is what a stack's host can do with an app.
type catalogTarget struct {
	Engine string
	// NoSecrets says why no secret can be written there, or is empty.
	NoSecrets string
}

// catalogHost asks the chosen host, "" for Brine's own. A paired host that does
// not answer is refused: its engine would be a guess.
func (h *catalogPages) catalogHost(ctx context.Context, id string) (catalogTarget, error) {
	target := catalogTarget{Engine: h.Engine}
	if target.Engine == "" {
		target.Engine = "docker"
	}
	ask := hostdeploy.LocalHost
	if id != "" {
		if !h.Deploys.PairedOn() {
			return target, errors.New("Paired hosts are off.")
		}
		if _, paired := h.fleet.dir.Get(id); !paired {
			return target, errors.New("That host is not paired.")
		}
		ask = id
	} else if !h.Deploys.LocalOn() {
		target.NoSecrets = "Brine cannot write secrets on this machine."
		return target, nil
	}
	ctx, cancel := context.WithTimeout(ctx, catalogHostTimeout)
	defer cancel()
	var d *agentapi.DescribeResponse
	client, err := h.Deploys.Client(ask)
	if err == nil {
		d, err = client.Describe(ctx, &agentapi.DescribeRequest{})
	}
	if id != "" {
		switch d.GetEngine().GetKind() {
		case agentapi.EngineKind_ENGINE_KIND_DOCKER:
			target.Engine = "docker"
		case agentapi.EngineKind_ENGINE_KIND_PODMAN:
			target.Engine = "podman"
		default:
			return target, errors.New("The host did not say which engine it has. Check that it is connected.")
		}
	}
	info := d.GetDeploy()
	switch {
	case err != nil || info == nil:
		target.NoSecrets = "The host cannot be asked to write secrets: it is not answering or is read-only."
	case !info.GetSecretFiles():
		target.NoSecrets = "The host cannot take secret files: its engine is rootless or remaps users."
	}
	return target, nil
}

// madeStack is a stack made from an app. Unwritten are the secrets it needs
// that have no file yet.
type madeStack struct {
	Host      string   `json:"host"` // as its address names it
	Name      string   `json:"name"`
	Unwritten []string `json:"secrets_needed"`
}

// makeFromApp makes a stack from an app and a form's answers, or nothing and
// says why. Secrets are written only for a browser session, which is who may
// type one; without typed none is taken. No problem repeats a value.
func (h *catalogPages) makeFromApp(w http.ResponseWriter, r *http.Request, source string, app catalog.App, name, host string, value func(string) string, typed bool) (made madeStack, problems []entryProblem, ok bool) {
	refuseAll := func(why []entryProblem) (madeStack, []entryProblem, bool) { return madeStack{}, why, true }
	refuse := func(entry, why string) (madeStack, []entryProblem, bool) {
		return refuseAll([]entryProblem{{Entry: entry, Why: why}})
	}
	if err := store.ValidateNewStackName(name); err != nil {
		return refuse("stack", err.Error())
	}
	// The route names the app; the record names the stack too.
	audit.NoteTarget(r.Context(), storedHost(host), name, "")
	needs := app.SecretNames()
	if len(needs) > 0 && !secretfiles.ValidName(name) {
		return refuse("stack", "This app uses secrets: the stack name starts with a letter and has no “_”.")
	}
	target, err := h.catalogHost(r.Context(), host)
	if err != nil {
		return refuse("host", err.Error())
	}
	if len(needs) > 0 {
		if target.NoSecrets != "" {
			return refuse("host", "This app needs secrets. "+target.NoSecrets)
		}
	}
	answers, wrong := app.Answer(value, typed)
	if len(wrong) > 0 {
		for _, p := range wrong {
			problems = append(problems, entryProblem{"input_" + p.Input, p.Label, p.Why})
		}
		return refuseAll(problems)
	}
	defer func() {
		for _, s := range answers.Secrets {
			clear(s.Value)
		}
	}()
	recipe := app.Recipe
	// Brine's own apps are tested with the newest schema; another's is as written.
	if source == catalog.BuiltinSource {
		recipe = pkl.AmendingNewest(recipe)
	}
	stack, err := h.Agent.Dill().Variables.CreateStack(r.Context(), storedHost(host), name, catalog.RecipeFile,
		map[string]string{catalog.RecipeFile: pkl.WithStackName(recipe, name)}, answers.Variables, h.variableAuthority(r, ""))
	if err != nil {
		return refuseAll([]entryProblem{nameProblem("stack", name, err)})
	}
	defer h.Agent.Dill().LockStack(stack.ID)()
	if err = h.Stacks.RecordChange(stack.ID, auth.By(r.Context())); err != nil {
		if h.Agent.Dill().Variables.Forget(context.WithoutCancel(r.Context()), stack.ID) != nil || h.Stacks.Delete(stack.ID) != nil {
			return refuse("", "The stack was made, but its host or author could not be saved. Check it before deploying.")
		}
		return refuse("", "The stack's host or author could not be saved, so no stack was made.")
	}
	audit.NoteMade(r.Context(), stack.Host, name, stack.ID)
	audit.NoteObject(r.Context(), name)
	h.created(r, stack.ID)
	h.keepTie(stack.ID, source, app)
	var session context.Context
	if len(answers.Secrets) > 0 && auth.CookieAuthenticated(r) {
		if leased, release, ok := h.Auth.SubmissionLease(r); ok {
			defer release()
			session = leased
		}
	}
	return madeStack{Host: h.addressName(stack.Host), Name: name, Unwritten: h.writeSecrets(r, session, stack.ID, answers.Secrets)}, nil, true
}

// keepTie keeps with a stack just made which app it is of. Without it the stack
// is as good, and is only never told of a newer recipe.
func (h *catalogPages) keepTie(id store.StackID, source string, app catalog.App) {
	stack, err := h.Stacks.Get(id)
	if err == nil {
		err = h.Catalogs.SaveTie(stack.ID, catalog.Tie{Stack: stack.CreatedAt, Source: source, App: app.ID, Recipe: app.Recipe, Inputs: app.Inputs})
	}
	if err != nil {
		log.Printf("keep the app %s was made from: %v", h.Stacks.Label(id), err)
	}
}

// writeSecrets writes the secrets a catalog's app asked for, the way a typed
// one is, and names those it did not. The caller holds the stack, and session is
// the browser's submission lease, nil for any other request.
func (h *catalogPages) writeSecrets(r *http.Request, session context.Context, id store.StackID, secrets []catalog.Secret) []string {
	unwritten := []string{}
	// Once admitted a write is seen to its answer, whatever the browser does.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), typedSecretTimeout)
	defer cancel()
	for _, s := range secrets {
		if s.Value == nil || session == nil || session.Err() != nil || h.writeSecret(ctx, r, id, s) != nil {
			unwritten = append(unwritten, s.Name)
		}
	}
	return unwritten
}

func (h *catalogPages) writeSecret(ctx context.Context, r *http.Request, id store.StackID, s catalog.Secret) error {
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return err
	}
	snapshot, err := h.Secrets.Store.Load(id)
	if err != nil {
		return err
	}
	return h.Deploys.TypeSecret(ctx, stack, s.Name, snapshot.Revision, h.Auth.User(r), s.Value, nil)
}

// ---------------------------------------------------------------- API

type apiApp struct {
	Source string `json:"source"`
	// From is whose catalog it is: "Brine", or the repository's address.
	From string `json:"from"`
	catalog.App
}

type apiCatalogProblem struct {
	From    string `json:"from"`
	App     string `json:"app,omitempty"`
	Problem string `json:"problem"`
}

func writeCatalogJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// listedApps is every app with whose it is, and what could not be read.
func listedApps(shelves []catalogShelf) (apps []apiApp, problems []apiCatalogProblem) {
	apps, problems = []apiApp{}, []apiCatalogProblem{}
	for _, shelf := range shelves {
		for _, app := range shelf.Apps {
			apps = append(apps, apiApp{shelf.ID, shelf.Where(), app})
		}
		for _, b := range shelf.Broken {
			problems = append(problems, apiCatalogProblem{shelf.Where(), b.ID, b.Why})
		}
		if shelf.Problem != "" {
			problems = append(problems, apiCatalogProblem{From: shelf.Where(), Problem: shelf.Problem})
		}
	}
	return apps, problems
}

func (h *catalogPages) apiCatalog(w http.ResponseWriter, _ *http.Request) {
	shelves, unreadable := h.catalogShelves()
	apps, problems := listedApps(shelves)
	if unreadable {
		problems = append(problems, apiCatalogProblem{Problem: "The list of added catalogs cannot be read."})
	}
	writeCatalogJSON(w, http.StatusOK, map[string]any{"apps": apps, "problems": problems})
}

// apiCatalogCreate makes a stack from an app. It takes no secret: the answer
// names those to type on the stack's Variables tab.
func (h *catalogPages) apiCatalogCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source string            `json:"source"`
		App    string            `json:"app"`
		Name   string            `json:"name"`
		Host   string            `json:"host"`
		Values map[string]string `json:"values"`
	}
	fail := func(status int, message string, problems []string) {
		audit.Failed(w)
		writeCatalogJSON(w, status, map[string]any{"error": message, "problems": problems})
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCatalogBody))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
		fail(http.StatusBadRequest, "invalid request body", nil)
		return
	}
	app, shelf, err := h.catalogApp(req.Source, req.App)
	if err != nil {
		fail(http.StatusNotFound, err.Error(), nil)
		return
	}
	// A value the app would ignore is refused, and a secret above all.
	for key := range req.Values {
		i := slices.IndexFunc(app.Inputs, func(in catalog.Input) bool { return in.Name == key })
		if i < 0 || app.Inputs[i].Secret != "" {
			fail(http.StatusBadRequest, "values holds a key that is not an input of this app, or is a secret, which is typed in the browser", nil)
			return
		}
	}
	// What the form would prefill is used where nothing is said.
	value := func(name string) string {
		if v, given := req.Values[name]; given {
			return v
		}
		for _, in := range app.Inputs {
			if in.Name == name {
				return in.Default
			}
		}
		return ""
	}
	host, err := h.formHost(req.Host)
	if err != nil {
		fail(http.StatusBadRequest, "no stack was made", []string{"host: " + err.Error()})
		return
	}
	made, problems, ok := h.makeFromApp(w, r, shelf.ID, app, req.Name, host, value, false)
	switch {
	case !ok:
	case len(problems) > 0:
		fail(http.StatusBadRequest, "no stack was made", inWords(problems))
	default:
		writeCatalogJSON(w, http.StatusCreated, made)
	}
}
