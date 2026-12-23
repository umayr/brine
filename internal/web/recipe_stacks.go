package web

import (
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
func (h *Handler) recipeStackForm(w http.ResponseWriter, r *http.Request) {
	recipe, ok := recipes.Get(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "Recipe not found", http.StatusNotFound)
		return
	}
	h.render(w, r, "recipes/stack.html", &recipeStackData{pageData: pageData{Page: "recipes"}, Recipe: recipe})
}

// recipeStackCreate creates a stack from a recipe and a submitted form. It only
// creates: an existing stack is refused, and nothing is deployed.
func (h *Handler) recipeStackCreate(w http.ResponseWriter, r *http.Request) {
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
	if err := store.ValidateStackName(name); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	// The route names the recipe; the record names the stack too.
	audit.NoteTarget(r.Context(), "", name, "")
	files, secrets, problems := recipe.Build(name, h.engine, r.PostForm.Get)
	if len(problems) > 0 {
		h.renderAlert(w, "error", "No stack was created.\n"+strings.Join(problems, "\n"))
		return
	}
	creator, ok := h.store.(store.FilesCreator)
	if !ok {
		h.renderAlert(w, "error", "This stack store cannot create a stack from a recipe")
		return
	}
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	if _, err := creator.CreateFiles(name, recipes.MainFile, files); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	if err := h.store.RecordChange(name, auth.By(r.Context())); err != nil {
		state := "No stack was created"
		if h.store.Delete(name) != nil {
			state = "The stack was created"
		}
		h.renderAlert(w, "error", state+": who made it could not be saved")
		return
	}
	location := "/stacks/" + url.PathEscape(name) + "/edit"
	if len(secrets) > 0 {
		location += "?" + url.Values{"secret": secrets}.Encode()
	}
	w.Header().Set("HX-Redirect", location)
	w.WriteHeader(http.StatusOK)
}

// neededSecrets is what a stack just made from a recipe asks the editor to say:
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
