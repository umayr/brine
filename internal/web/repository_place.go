package web

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/repos"
)

// A repository's address, branch, folder, interval and submodules, changed on
// its page or through /api/repositories/{id}/place. See repos.PlaceChange.

type placeStack struct {
	repos.StackMove
	Ref   string       // the stack's "host/name"
	Files []sourceDiff // that differ
}

type placeView struct {
	*repos.PlaceReview
	Stacks []placeStack
}

func (h *repositoryPages) reviewPlace(r *http.Request, c repos.PlaceChange) (placeView, error) {
	review, err := h.Repos.ReviewPlace(r.Context(), chi.URLParam(r, "id"), c)
	if err != nil {
		return placeView{}, err
	}
	view := placeView{PlaceReview: review}
	for _, m := range review.Stacks {
		st := placeStack{StackMove: m, Ref: h.refOf(m.ID, hostdeploy.LocalHost, m.Stack)}
		if !m.Gone && m.Incoming != nil {
			for _, d := range diffSource(m.Current, m.Incoming, true) {
				if d.Change != "Unchanged" {
					st.Files = append(st.Files, d)
				}
			}
		}
		view.Stacks = append(view.Stacks, st)
	}
	return view, nil
}

// The page.

func placeForm(r *http.Request) (c repos.PlaceChange) {
	if r.ParseForm() != nil {
		return c
	}
	for name, to := range map[string]**string{"url": &c.URL, "branch": &c.Branch, "folder": &c.Folder, "poll_interval": &c.PollInterval} {
		if values := r.PostForm[name]; len(values) > 0 {
			*to = &values[0]
		}
	}
	// The form's hidden "off" comes before what the checkbox adds.
	if values := r.PostForm["submodules"]; len(values) > 0 {
		on := values[len(values)-1] == "on"
		c.Submodules = &on
	}
	return c
}

func (h *repositoryPages) repositoryPlaceReview(w http.ResponseWriter, r *http.Request) {
	view, err := h.reviewPlace(r, placeForm(r))
	if err != nil {
		h.repositoryAlert(w, err)
		return
	}
	h.render(w, "repository-place", view)
}

func (h *repositoryPages) repositoryPlace(w http.ResponseWriter, r *http.Request) {
	if err := h.Repos.ChangePlace(r.Context(), chi.URLParam(r, "id"), placeForm(r), r.PostFormValue("token"), auth.By(r.Context())); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Refresh", "true")
}

// The API.

type apiDiff struct {
	Path   string   `json:"path"`
	Change string   `json:"change"`
	Note   string   `json:"note,omitempty"`
	Lines  []string `json:"lines,omitempty"`
}

func apiDiffs(list []sourceDiff) []apiDiff {
	files := make([]apiDiff, 0, len(list))
	for _, d := range list {
		f := apiDiff{Path: d.Path, Change: d.Change, Note: d.Unavailable}
		for _, l := range d.Lines {
			f.Lines = append(f.Lines, l.Prefix+l.Text)
		}
		files = append(files, f)
	}
	return files
}

func (h *repositoryPages) apiRepositoryPlaceReview(w http.ResponseWriter, r *http.Request) {
	var body repos.PlaceChange
	if !repositoryBody(w, r, &body) {
		return
	}
	view, err := h.reviewPlace(r, body)
	if err != nil {
		repositoryError(w, err)
		return
	}
	type stack struct {
		Stack     string    `json:"stack"`
		Folder    string    `json:"folder"`
		NewFolder string    `json:"new_folder"`
		Gone      bool      `json:"gone"`
		Held      bool      `json:"held"`
		Note      string    `json:"note,omitempty"`
		Files     []apiDiff `json:"files"`
	}
	stacks := make([]stack, 0, len(view.Stacks))
	for _, st := range view.Stacks {
		stacks = append(stacks, stack{st.Stack, st.From, st.Folder, st.Gone, st.Held, st.Note, apiDiffs(st.Files)})
	}
	to := view.Repository.Redacted()
	repositoryJSON(w, http.StatusOK, map[string]any{
		"token": view.Token, "url": to.URL, "branch": to.Branch, "folder": to.Folder, "poll_interval": to.PollInterval, "submodules": to.Submodules,
		"commit": to.LastCommit, "submodule_commits": append([]gitpkg.Submodule{}, view.Submodules...),
		"stacks": stacks, "new": append([]repos.Folder{}, view.New...),
	})
}

func (h *repositoryPages) apiRepositoryPlace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		repos.PlaceChange
		Token string `json:"token"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	id := chi.URLParam(r, "id")
	err := h.Repos.ChangePlace(r.Context(), id, body.PlaceChange, body.Token, auth.By(r.Context()))
	if err == nil {
		var view repositoryView
		if view, err = h.repositoryView(id); err == nil {
			repositoryJSON(w, http.StatusOK, view)
			return
		}
	}
	repositoryError(w, err)
}
