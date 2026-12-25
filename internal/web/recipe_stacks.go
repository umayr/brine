package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

type recipeStackData struct {
	pageData
	Recipe recipes.Recipe
}

// recipeStackForm draws a recipe's form from its description; nothing of the
// recipe is evaluated.
func (h *catalogPages) recipeStackForm(w http.ResponseWriter, r *http.Request) {
	recipe, ok := recipes.Get(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "Recipe not found", http.StatusNotFound)
		return
	}
	h.render(w, "recipes/stack.html", &recipeStackData{pageData: h.head(r, "recipes"), Recipe: recipe})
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
		h.renderAlert(w, "error", err.Error())
		return
	}
	// The route names the recipe; the record names the stack too.
	audit.NoteTarget(r.Context(), "", name, "")
	files, secrets, problems := recipe.Build(name, h.Engine, r.PostForm.Get)
	if len(problems) > 0 {
		h.renderAlert(w, "error", "No stack was created.\n"+strings.Join(problems, "\n"))
		return
	}
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if _, err := h.Stacks.CreateFiles(name, recipes.MainFile, files); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	if err := h.Stacks.RecordMaker(name, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return
	}
	h.created(r, name)
	location := "/stacks/" + url.PathEscape(name)
	if len(secrets) > 0 {
		location += "?" + url.Values{"secret": secrets}.Encode()
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

// lackedSecrets names, for the address of the page that follows, the secrets a
// stack just made grants that have no file on its host. It says nothing when
// they cannot be asked about: a Plan says it then.
func (h *catalogPages) lackedSecrets(ctx context.Context, name string) url.Values {
	stack, err := h.Stacks.Get(name)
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
