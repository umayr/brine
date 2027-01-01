package web

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

func (h *catalogPages) recipeList(w http.ResponseWriter, r *http.Request) {
	byCategory, err := h.Recipes.ListByCategory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.render(w, "recipes/index.html", &recipeListData{
		pageData:   h.head(r, "recipes").under("/stacks/new?source=pkl"),
		ByCategory: byCategory,
	})
}

func (h *catalogPages) recipeNew(w http.ResponseWriter, r *http.Request) {
	h.render(w, "recipes/editor.html", &recipeEditorData{
		pageData: h.head(r, "recipes").under("/recipes"),
		Recipe:   nil,
	})
}

func (h *catalogPages) recipeEditor(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	recipe, err := h.Recipes.Get(slug)
	if err != nil {
		http.Error(w, "Recipe not found", http.StatusNotFound)
		return
	}
	h.render(w, "recipes/editor.html", &recipeEditorData{
		pageData: h.head(r, "recipes").under("/recipes"),
		Recipe:   recipe,
	})
}

// --- HTMX partials ---

func (h *catalogPages) recipeCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	name := r.FormValue("name")
	category := r.FormValue("category")
	description := r.FormValue("description")
	body := r.FormValue("body")

	if name == "" || body == "" {
		h.renderAlert(w, "error", "Name and body are required")
		return
	}
	recipe, err := h.Recipes.Create(name, category, description, body)
	if err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", "/recipes/"+recipe.Slug+"/edit")
	w.WriteHeader(http.StatusOK)
}

func (h *catalogPages) recipeUpdate(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	body := r.FormValue("body")
	name := r.FormValue("name")
	category := r.FormValue("category")
	description := r.FormValue("description")

	if _, err := h.Recipes.Update(slug, body); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	if name != "" {
		if _, err := h.Recipes.UpdateMeta(slug, name, category, description); err != nil {
			h.renderAlert(w, "error", "The text was saved, but the name, category and description were not. Check local recipe storage.")
			return
		}
	}
	h.renderAlert(w, "success", "Saved")
}

func (h *catalogPages) recipeDelete(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	if err := h.Recipes.Delete(slug); err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("HX-Redirect", "/recipes")
	w.WriteHeader(http.StatusOK)
}

// Count is the number of building blocks across all categories, shown beside their heading.
func (d *recipeListData) Count() int {
	n := 0
	for _, blocks := range d.ByCategory {
		n += len(blocks)
	}
	return n
}

type recipeListData struct {
	pageData
	ByCategory map[string][]*store.Recipe
}

type recipeEditorData struct {
	pageData
	Recipe *store.Recipe
}
