package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

// recipeStackForm draws a recipe's form from its description; nothing of the
// recipe is evaluated.
func (h *catalogPages) recipeStackForm(w http.ResponseWriter, r *http.Request) {
	recipe, ok := recipes.Get(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "Recipe not found", http.StatusNotFound)
		return
	}
	form := appForm{ID: "starter-" + recipe.ID, Post: "/web/recipe-stacks/" + recipe.ID, About: recipe.Summary, Name: h.freeName("", recipe.ID), StrictName: recipe.UsesSecrets(), Hosts: h.catalogHostChoices(false)}
	for _, f := range recipe.Fields {
		in := catalog.Input{Name: f.Name, Label: f.Label, Type: catalog.TypeText, Default: f.Value(), Required: true}
		if f.IsPort() {
			in.Type = catalog.TypePort
		}
		form.More = append(form.More, appField{Input: in, ID: form.ID + "-" + f.Name, Name: f.Name, Value: in.Default, Label: f.Label, Help: f.Help})
	}
	h.render(w, "app-form", form)
}

// recipeStackCreate creates a stack from a recipe and a submitted form. It only
// creates: an existing stack is refused, and nothing is deployed.
func (h *catalogPages) recipeStackCreate(w http.ResponseWriter, r *http.Request) {
	recipe, ok := recipes.Get(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "Recipe not found", http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	name := r.PostForm.Get("stack")
	if err := store.ValidateNewStackName(name); err != nil {
		h.refuseEntries(w, "No stack was created", nameProblem("stack", name, err))
		return
	}
	host, err := h.formHost(r.PostForm.Get("host"))
	if err != nil {
		h.refuseEntries(w, "No stack was created", entryProblem{Entry: "host", Why: err.Error()})
		return
	}
	// The route names the recipe; the record names the stack too.
	audit.NoteTarget(r.Context(), host, name, "")
	files, secrets, problems := recipe.Build(name, h.Engine, r.PostForm.Get)
	if len(problems) > 0 {
		refused := make([]entryProblem, len(problems))
		for i, p := range problems {
			refused[i] = entryProblem{Entry: cmp.Or(p.Field, "stack"), Why: p.Why}
		}
		h.refuseEntries(w, "No stack was created", refused...)
		return
	}
	made, err := h.Stacks.CreateFiles(host, name, recipes.MainFile, files)
	if err != nil {
		h.refuseEntries(w, "No stack was created", nameProblem("stack", name, err))
		return
	}
	audit.NoteMade(r.Context(), made.Host, name, made.ID)
	defer h.Agent.Dill().LockStack(made.ID)()
	if err := h.Stacks.RecordMaker(made.ID, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}
	h.created(r, made.ID)
	left := url.Values{}
	if len(secrets) > 0 {
		left["secret"] = secrets
	}
	w.Header().Set("HX-Redirect", madeLocation(r, h.at(made), left))
	w.WriteHeader(http.StatusOK)
}

// lackedSecrets names, for the address of the page that follows, the secrets a
// stack just made grants that have no file on its host. It says nothing when
// they cannot be asked about: a Plan says it then.
func (h *catalogPages) lackedSecrets(ctx context.Context, id store.StackID) url.Values {
	stack, err := h.Stacks.Get(id)
	if err != nil {
		return nil
	}
	declared, err := h.Deploys.DeclaredSecrets(ctx, stack)
	if err != nil || len(declared) == 0 {
		return nil
	}
	h.Deploys.SecretStatus(ctx, stack, declared)
	values := url.Values{}
	for _, s := range declared {
		if s.Status != "present" {
			values.Add("secret", s.Name)
		}
	}
	return values
}

// neededSecrets is what a stack just made asks its next page to say:
// the secret names in the address, of which only well-formed ones are shown.
func neededSecrets(r *http.Request) []string {
	var names []string
	for _, name := range r.URL.Query()["secret"] {
		if recipes.ValidSecretName(name) && len(names) < 8 {
			names = append(names, name)
		}
	}
	return names
}
