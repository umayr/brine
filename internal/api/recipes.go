package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

type recipeHandler struct {
	*API
}

func (h *recipeHandler) list(w http.ResponseWriter, r *http.Request) {
	recipes, err := h.Recipes.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Recipe list unavailable; check local recipe storage")
		return
	}
	writeJSON(w, http.StatusOK, recipes)
}

func (h *recipeHandler) get(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	recipe, err := h.Recipes.Get(slug)
	if err != nil {
		writeError(w, http.StatusNotFound, "Recipe unavailable; check the recipe name and local recipe storage")
		return
	}
	writeJSON(w, http.StatusOK, recipe)
}

func (h *recipeHandler) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Category    string `json:"category"`
		Description string `json:"description"`
		Body        string `json:"body"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Name == "" || body.Body == "" {
		writeError(w, http.StatusBadRequest, "name and body are required")
		return
	}
	recipe, err := h.Recipes.Create(body.Name, body.Category, body.Description, body.Body)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, recipe)
}

func (h *recipeHandler) update(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	var body struct {
		Body *string `json:"body"` // "" saves an empty recipe
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Body == nil {
		writeError(w, http.StatusBadRequest, "body is required")
		return
	}
	recipe, err := h.Recipes.Update(slug, *body.Body)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, recipe)
}

func (h *recipeHandler) updateMeta(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	var body struct {
		Name        string `json:"name"`
		Category    string `json:"category"`
		Description string `json:"description"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	recipe, err := h.Recipes.UpdateMeta(slug, body.Name, body.Category, body.Description)
	if err != nil {
		if errors.Is(err, store.ErrRecipeNotFound) {
			writeError(w, http.StatusNotFound, "Recipe not found")
		} else {
			writeError(w, http.StatusInternalServerError, "Recipe metadata update unavailable; check local recipe storage")
		}
		return
	}
	writeJSON(w, http.StatusOK, recipe)
}

func (h *recipeHandler) delete(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	if err := h.Recipes.Delete(slug); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
