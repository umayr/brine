package api

import (
	"errors"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
)

// A stack's kept versions are read here, by whoever may read its files. Restoring
// one and clearing the old ones take a person at the stack's page.

type apiVersion struct {
	Number int         `json:"number"`
	How    history.How `json:"how"`
	From   int         `json:"from,omitempty"`
	By     string      `json:"by,omitempty"`
	// AcceptedBy is who accepted a proposal, whose author By is.
	AcceptedBy string    `json:"accepted_by,omitempty"`
	At         time.Time `json:"at"`
	Entrypoint string    `json:"entrypoint"`
	// ChangedFiles is only in the list.
	ChangedFiles *int             `json:"changed_files,omitempty"`
	Files        []apiVersionFile `json:"files,omitempty"`
}

// apiVersionFile has its text, or the bytes of a file that is not text.
type apiVersionFile struct {
	Filename string  `json:"filename"`
	Content  *string `json:"content,omitempty"`
	Bytes    []byte  `json:"content_base64,omitempty"`
}

func versionOf(v history.Version) apiVersion {
	return apiVersion{Number: v.Number, How: v.How, From: v.From, By: v.By, AcceptedBy: v.AcceptedBy, At: v.At, Entrypoint: v.Entrypoint}
}

// versioned holds the workspace stack that r names, to read its versions.
func (h *stackHandler) versioned(w http.ResponseWriter, r *http.Request) (*store.Stack, func(), bool) {
	privateResponse(w)
	id, ok := h.stackAt(w, r)
	if !ok {
		return nil, nil, false
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return nil, nil, false
	}
	stack, err := h.Stacks.Get(id)
	switch {
	case errors.Is(err, store.ErrStackNotFound):
		writeError(w, http.StatusNotFound, "stack not found")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "the stack's data cannot be read")
	case stack.Git != nil:
		writeError(w, http.StatusConflict, "this stack's files come from Git, which has their history")
	default:
		return stack, unlock, true
	}
	unlock()
	return nil, nil, false
}

func versionError(w http.ResponseWriter, stack string, err error) {
	switch {
	case errors.Is(err, history.ErrNoVersion):
		writeError(w, http.StatusNotFound, "version not found")
	case errors.Is(err, history.ErrOff):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error(), "code": "history_off"})
	default:
		log.Printf("the history of %s: %v", stack, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": history.ErrUnreadable.Error(), "code": "history_unreadable"})
	}
}

// listVersions lists versions, newest first: ?limit= of them, 50 or at most 200,
// after the first ?skip=.
func (h *stackHandler) listVersions(w http.ResponseWriter, r *http.Request) {
	stack, unlock, ok := h.versioned(w, r)
	if !ok {
		return
	}
	defer unlock()
	number := func(name string, otherwise, most int) int {
		n, err := strconv.Atoi(r.URL.Query().Get(name))
		if err != nil || n < 0 {
			return otherwise
		}
		return min(n, most)
	}
	limit := max(1, number("limit", 50, 200))
	// One more says whether there are any.
	list, err := h.Versions.List(r.Context(), stack, number("skip", 0, 1<<30), limit+1)
	if err != nil {
		versionError(w, stack.Name, err)
		return
	}
	out := struct {
		Versions []apiVersion `json:"versions"`
		More     bool         `json:"more"`
	}{[]apiVersion{}, len(list) > limit}
	for _, v := range list[:min(len(list), limit)] {
		a := versionOf(v)
		a.ChangedFiles = &v.Changed
		out.Versions = append(out.Versions, a)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *stackHandler) getVersion(w http.ResponseWriter, r *http.Request) {
	stack, unlock, ok := h.versioned(w, r)
	if !ok {
		return
	}
	defer unlock()
	number, err := strconv.Atoi(chi.URLParam(r, "number"))
	if err != nil {
		versionError(w, stack.Name, history.ErrNoVersion)
		return
	}
	v, files, err := h.Versions.Read(r.Context(), stack, number)
	if err != nil {
		versionError(w, stack.Name, err)
		return
	}
	out := versionOf(v)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := apiVersionFile{Filename: name}
		if content := files[name].Content; store.IsBinary(content) {
			file.Bytes = content
		} else {
			text := string(content)
			file.Content = &text
		}
		out.Files = append(out.Files, file)
	}
	writeJSON(w, http.StatusOK, out)
}
