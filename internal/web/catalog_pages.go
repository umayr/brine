package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
)

// catalogPages are the ready-made apps, the snippets, and the stacks made of them.
type catalogPages struct{ *Handler }

func (h *catalogPages) routes(r router) {
	r.short.Get("/api/catalog", h.apiCatalog)
	r.short.Post("/api/catalog/stacks", h.apiCatalogCreate)
	r.short.Get("/api/stacks/{host}/{name}/recipe", h.apiStackRecipe)
	r.short.Get("/web/catalog/{source}/{app}", h.catalogForm)
	r.short.Post("/web/catalog/{source}/{app}", h.catalogCreate)
	r.short.Get("/settings/catalogs", h.settingsCatalogs)
	r.short.Get("/stacks/{host}/{name}/recipe", h.recipePage)
	r.short.Post("/stacks/{host}/{name}/recipe", h.recipePreview)
	r.short.Post("/stacks/{host}/{name}/recipe/accept", h.recipeAccept)
	r.short.Post("/stacks/{host}/{name}/recipe/skip", h.recipeSkip)
	r.short.Post("/settings/catalogs/{id}/remove", h.catalogChange(removeCatalog))
	r.long.Post("/settings/catalogs", h.catalogChange(addCatalog))
	r.long.Post("/settings/catalogs/{id}/refresh", h.catalogChange(refreshCatalog))
	r.short.Get("/recipes", h.recipeList)
	r.short.Get("/recipes/new", h.recipeNew)
	r.short.Post("/web/recipes", h.recipeCreate)
	r.short.Get("/recipes/{slug}/edit", h.recipeEditor)
	r.short.Put("/web/recipes/{slug}", h.recipeUpdate)
	r.short.Delete("/web/recipes/{slug}", h.recipeDelete)
	r.short.Get("/web/recipe-stacks/{id}", h.recipeStackForm)
	r.short.Post("/web/recipe-stacks/{id}", h.recipeStackCreate)
}

// catalogHostChoice is a paired host as the form offers it. Why says it cannot
// be chosen.
type catalogHostChoice struct{ ID, Name, Why string }

// catalogForm is the form of one app, which New stack opens in place.
func (h *catalogPages) catalogForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	app, shelf, err := h.catalogApp(chi.URLParam(r, "source"), chi.URLParam(r, "app"))
	if err != nil {
		http.Error(w, "App not found", http.StatusNotFound)
		return
	}
	secrets := len(app.SecretNames()) > 0
	form := appForm{
		ID: partID("app", shelf.ID, app.ID), Post: "/web/catalog/" + url.PathEscape(shelf.ID) + "/" + url.PathEscape(app.ID),
		About: app.About, Website: app.Website, Name: h.freeName("", app.ID), StrictName: secrets, Hosts: h.catalogHostChoices(secrets), Here: h.machineName(r.Context()),
	}
	if shelf.Source != nil {
		form.From = shelf.Where()
	}
	if secrets {
		h.secretsOf(r, &form)
	}
	for _, in := range app.Inputs {
		switch field := newAppField(form.ID, in, in.Default); {
		case in.Secret != "" && form.NoSecrets != "":
		case in.Required && in.Default == "" && !in.Generate:
			form.First = append(form.First, field)
		default:
			form.More = append(form.More, field)
		}
	}
	h.render(w, "app-form", form)
}

// secretsOf says in a form whether Brine can store the secrets of its app, so
// that it asks for none it would have to drop.
func (h *catalogPages) secretsOf(r *http.Request, form *appForm) {
	here, _ := h.catalogHost(r.Context(), "")
	form.HereWhy = here.NoSecrets
	elsewhere := slices.ContainsFunc(form.Hosts, func(c catalogHostChoice) bool { return c.Why == "" })
	switch {
	case here.NoSecrets != "" && !elsewhere:
		form.NoSecrets, form.Refused = here.NoSecrets, true
	case !auth.CookieAuthenticated(r):
		form.NoSecrets = "Secrets are typed in a browser session, and this is none. Put the secret files on the host before you deploy the stack."
	}
}

// catalogHostChoices reads what each host last said of itself; nothing is asked
// of it until the form is sent.
func (h *Handler) catalogHostChoices(secrets bool) []catalogHostChoice {
	if !h.Deploys.PairedOn() {
		return nil
	}
	var out []catalogHostChoice
	for _, host := range h.fleet.dir.List() {
		c := catalogHostChoice{ID: host.ID, Name: host.Name}
		if c.Name == "" {
			c.Name = host.ID
		}
		switch {
		case !host.Connected || host.Refused != "":
			c.Why = "not connected"
		case secrets && !host.Description.GetDeploy().GetSecretFiles():
			c.Why = "cannot take this app's secrets"
		}
		out = append(out, c)
	}
	return out
}

// catalogCreate makes a stack from the submitted form, or nothing.
func (h *catalogPages) catalogCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	app, shelf, err := h.catalogApp(chi.URLParam(r, "source"), chi.URLParam(r, "app"))
	if err != nil {
		h.renderAlert(w, "error", "No stack was created. The app is no longer in the catalog.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCatalogBody+int64(len(app.SecretNames()))*typedSecretBody)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		h.renderAlert(w, "error", "No stack was created. Invalid or oversized form data.")
		return
	}
	// A browser sends CRLF for each newline.
	value := func(name string) string { return strings.ReplaceAll(r.PostForm.Get("input_"+name), "\r\n", "\n") }
	made, wrong, ok := h.makeFromApp(w, r, shelf.ID, app, r.PostForm.Get("stack"), r.PostForm.Get("host"), value, auth.CookieAuthenticated(r))
	if !ok {
		return
	}
	if len(wrong) > 0 {
		h.refuseEntries(w, "No stack was created", wrong...)
		return
	}
	left := url.Values{}
	if len(made.Unwritten) > 0 {
		left["secret"] = made.Unwritten
	}
	w.Header().Set("HX-Redirect", madeLocation(r, made.Host+"/"+made.Name, left))
	w.WriteHeader(http.StatusOK)
}

// ---------------------------------------------------------------- Settings

type catalogRow struct {
	ID, Address, Branch, Fetched, Problem string
	Apps                                  int
	Broken                                []catalog.Broken
}

type catalogSettingsData struct {
	pageData
	BrowserSession, Unreadable bool
	Catalogs                   []catalogRow
}

func (h *catalogPages) settingsCatalogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := &catalogSettingsData{pageData: h.head(r, "settings"), BrowserSession: auth.CookieAuthenticated(r)}
	shelves, unreadable := h.catalogShelves()
	d.Unreadable = unreadable
	for _, s := range shelves {
		if s.Source != nil {
			d.Catalogs = append(d.Catalogs, catalogRow{ID: s.ID, Address: s.Where(), Branch: s.Source.Branch,
				Fetched: s.Source.Fetched.Format("2006-01-02 15:04 UTC"), Problem: s.Problem, Apps: len(s.Apps), Broken: s.Broken})
		}
	}
	h.render(w, "settings/catalogs.html", d)
}

// catalogChange runs one change to the added catalogs, which only the owner's
// browser session may make: a clone uses the saved Git credentials.
func (h *catalogPages) catalogChange(change func(context.Context, *catalog.Sources, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !auth.CookieAuthenticated(r) {
			http.Error(w, "Sign in with a browser session to manage catalogs.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		ctx, cancel := git.CreateContext(r.Context(), 0)
		defer cancel()
		if err := change(ctx, h.Catalogs, r); err != nil {
			h.renderAlert(w, "error", catalogFailure(err))
			return
		}
		w.Header().Set("HX-Redirect", "/settings/catalogs")
	}
}

// catalogFailure never passes on what Git said, which can hold a credential.
func catalogFailure(err error) string {
	switch {
	case errors.Is(err, gitcred.ErrPasswordInURL):
		return gitcred.ErrPasswordInURL.Error()
	case errors.Is(err, git.ErrNoGit):
		return git.ErrNoGit.Error()
	case errors.Is(err, git.ErrSignIn):
		return "Git could not clone the repository: " + git.ErrSignIn.Error()
	case errors.Is(err, git.ErrNoBranch):
		return "Git could not clone the repository: it has no branch of that name."
	case errors.Is(err, catalog.ErrNoApps), errors.Is(err, catalog.ErrSourceExists), errors.Is(err, catalog.ErrTooMany), errors.Is(err, catalog.ErrSourceNotFound):
		return "Not saved: " + err.Error() + "."
	}
	return "Git could not clone the repository; check the URL, the branch and the credential in Settings → Git."
}

func addCatalog(ctx context.Context, s *catalog.Sources, r *http.Request) error {
	source, err := s.Add(ctx, r.PostForm.Get("url"), r.PostForm.Get("branch"))
	if err == nil {
		audit.NoteObject(r.Context(), source.ID)
	}
	return err
}

func refreshCatalog(ctx context.Context, s *catalog.Sources, r *http.Request) error {
	return s.Refresh(ctx, chi.URLParam(r, "id"))
}

func removeCatalog(_ context.Context, s *catalog.Sources, r *http.Request) error {
	return s.Remove(chi.URLParam(r, "id"))
}
