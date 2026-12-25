package web

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

func (h *catalogPages) recipeList(w http.ResponseWriter, r *http.Request) {
	byCategory, err := h.Recipes.ListByCategory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.render(w, "recipes/index.html", &recipeListData{
		pageData:   h.head(r, "recipes"),
		Recipes:    recipes.All(),
		ByCategory: byCategory,
	})
}

func (h *catalogPages) recipeNew(w http.ResponseWriter, r *http.Request) {
	h.render(w, "recipes/editor.html", &recipeEditorData{
		pageData: h.head(r, "recipes"),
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
		pageData: h.head(r, "recipes"),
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

func (h *catalogPages) recipeRows(w http.ResponseWriter, r *http.Request) {
	byCategory, err := h.Recipes.ListByCategory()
	if err != nil {
		h.renderAlert(w, "error", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	for cat, recipes := range byCategory {
		fmt.Fprintf(w, `<tr class="lib-group"><td colspan="4" class="lib-group-cell">%s</td></tr>`, htmlEscape(cat))
		for _, recipe := range recipes {
			fmt.Fprintf(w, `<tr id="recipe-%s">
  <td class="ui-mono lib-cell-name">%s</td>
  <td class="lib-cell-note">%s</td>
  <td class="lib-cell-desc">%s</td>
  <td class="lib-cell-act">
    <a href="/recipes/%s/edit" class="ui-button ui-button-ghost ui-button-xs">Edit</a>
    <button class="ui-button ui-button-ghost ui-button-xs lib-danger"
      hx-delete="/web/recipes/%s"
      hx-target="#recipe-%s"
      hx-swap="outerHTML"
      data-ask="Delete recipe"
      hx-confirm="Delete recipe %s?"
    >Delete</button>
  </td>
</tr>`, htmlEscape(recipe.Slug), htmlEscape(recipe.Name), htmlEscape(recipe.Category), htmlEscape(recipe.Description), htmlEscape(recipe.Slug), htmlEscape(recipe.Slug), htmlEscape(recipe.Slug), htmlEscape(recipe.Name))
		}
	}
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
	Recipes    []recipes.Recipe
	ByCategory map[string][]*store.Recipe
}

type recipeEditorData struct {
	pageData
	Recipe *store.Recipe
}
