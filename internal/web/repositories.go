package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/store"
)

// Connected repositories: the pages and /api/repositories. Every route is the
// owner's, as a route that is not in auth's table is.

// EnableRepositories is startup-only.
func (h *Handler) EnableRepositories(s *repos.Service) { h.repos = s }

func (h *Handler) mountRepositories(r chi.Router, timeouts httpx.Timeouts) {
	found := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if h.repos == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			next(w, r)
		}
	}
	// Cloning and fetching get the time creating a Git stack has.
	r.Post("/api/repositories", found(h.apiRepositoryConnect))
	r.Post("/web/repositories", found(h.repositoryConnect))
	r.Group(func(r chi.Router) {
		r.Use(httpx.Timeout(timeouts.Lifecycle))
		r.Post("/api/repositories/{id}/sync", found(h.apiRepositorySync))
		r.Post("/api/repositories/{id}/stacks", found(h.apiRepositoryAdd))
		r.Post("/web/repositories/{id}/sync", found(h.repositorySync))
		r.Post("/web/repositories/{id}/stacks", found(h.repositoryAdd))
		r.Post("/api/repositories/{id}/place/review", found(h.apiRepositoryPlaceReview))
		r.Post("/api/repositories/{id}/place", found(h.apiRepositoryPlace))
		r.Post("/web/repositories/{id}/place/review", found(h.repositoryPlaceReview))
		r.Post("/web/repositories/{id}/place", found(h.repositoryPlace))
	})
	r.Group(func(r chi.Router) {
		r.Use(httpx.Timeout(timeouts.Default))
		r.Get("/repositories", found(h.repositoryList))
		r.Get("/repositories/{id}", found(h.repositoryDetail))
		r.Post("/web/repositories/{id}/remove", found(h.repositoryRemove))
		r.Post("/web/repositories/{id}/switch", found(h.repositorySwitchReview))
		r.Post("/web/repositories/{id}/switch/apply", found(h.repositorySwitch))
		r.Get("/api/repositories", found(h.apiRepositoryList))
		r.Get("/api/repositories/{id}", found(h.apiRepository))
		r.Delete("/api/repositories/{id}", found(h.apiRepositoryRemove))
		r.Get("/api/repositories/{id}/switch", found(h.apiRepositoryCompare))
		r.Post("/api/repositories/{id}/switch", found(h.apiRepositorySwitch))
	})
}

// repositoryFailure is the status and words of a failed request.
func repositoryFailure(err error) (int, string) {
	var field *repos.FieldError
	var busy *repos.BusyError
	switch {
	case errors.As(err, &field):
		return http.StatusBadRequest, err.Error()
	case errors.As(err, &busy), errors.Is(err, repos.ErrUnfinished):
		return http.StatusConflict, err.Error()
	case errors.Is(err, repos.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, errOwnerSession):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, repos.ErrInUse), errors.Is(err, repos.ErrUnknownUse), errors.Is(err, repos.ErrStale):
		return http.StatusConflict, err.Error()
	case errors.Is(err, gitpkg.ErrClone):
		return http.StatusBadGateway, gitpkg.CreateFailure(err)
	}
	return http.StatusBadGateway, store.RedactURLs(err.Error())
}

func (h *Handler) connectRepository(r *http.Request, spec repos.Spec) (repos.Repository, error) {
	ctx, cancel := gitpkg.CreateContext(r.Context(), h.deployTimeout)
	defer cancel()
	return h.repos.Connect(ctx, spec)
}

// repositoryHosts are the targets a new stack can be given, Brine's own first.
func (h *Handler) repositoryHosts() []targetChoice {
	choices := []targetChoice{{Name: h.hostName(hostdeploy.LocalHost)}}
	if h.deploys.PairedOn() {
		for _, host := range h.hosts.dir.List() {
			name := host.Name
			if name == "" {
				name = host.ID
			}
			choices = append(choices, targetChoice{ID: host.ID, Name: name})
		}
	}
	return choices
}

type addRequest struct {
	Folder string `json:"folder"`
	Name   string `json:"name"`
	Host   string `json:"host"`
}

type addResult struct {
	Folder string `json:"folder"`
	Name   string `json:"name"`
	Error  string `json:"error,omitempty"`
}

// addStacks adds each folder asked for; one that fails does not stop the rest.
func (h *Handler) addStacks(ctx context.Context, id string, wanted []addRequest) []addResult {
	hosts := h.repositoryHosts()
	out := make([]addResult, 0, len(wanted))
	for _, want := range wanted {
		result := addResult{Folder: want.Folder, Name: want.Name}
		switch {
		case !slices.ContainsFunc(hosts, func(c targetChoice) bool { return c.ID == want.Host }):
			result.Error = "host: that host is not paired"
		default:
			if _, err := h.repos.Add(ctx, id, want.Folder, want.Name, want.Host); err != nil {
				_, result.Error = repositoryFailure(err)
			} else if err := h.store.RecordChange(want.Name, auth.By(ctx)); err != nil {
				result.Error = "the stack was created, but who made it could not be saved"
			}
		}
		out = append(out, result)
	}
	return out
}

func (h *Handler) syncRepository(ctx context.Context, id string, useRemote bool) ([]string, error) {
	if useRemote {
		if err := h.repos.UseRemote(ctx, id); err != nil {
			return nil, err
		}
	}
	moved, err := h.repos.Sync(ctx, id)
	if h.repositoryMoved != nil {
		for _, name := range moved {
			h.repositoryMoved(name)
		}
	}
	return moved, err
}

// SetRepositoryMoved is startup-only: told of each stack a sync moved, so that
// its auto-deploy need not wait for its next pass.
func (h *Handler) SetRepositoryMoved(f func(string)) { h.repositoryMoved = f }

func (h *Handler) switchStack(w http.ResponseWriter, r *http.Request, id, stack, folder, token string) error {
	if store.ValidateStackName(stack) != nil {
		return &repos.FieldError{Field: "stack", Problem: "no such stack can be read"}
	}
	// Whoever switches the source changed what a plan of the stack reads.
	if st, err := h.store.Get(stack); err == nil && st.Git == nil {
		made, ok := h.changing(w, r, stack)
		if !ok {
			return errResponded
		}
		defer made()
	}
	return h.repos.Switch(r.Context(), id, stack, folder, token)
}

var errResponded = errors.New("already answered")

// fetchRepository fetches the repository a stack was added from, so that a
// person's pull is not left with what the last poll saw.
func (h *Handler) fetchRepository(ctx context.Context, stack *store.Stack) error {
	if stack.Git == nil || stack.Git.Repository == "" || h.repos == nil {
		return nil
	}
	_, err := h.repos.Fetch(ctx, stack.Git.Repository)
	return err
}

// The API.

func repositoryJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func repositoryError(w http.ResponseWriter, err error) {
	status, message := repositoryFailure(err)
	repositoryJSON(w, status, map[string]string{"error": message})
}

// repositoryBody reads a request's JSON, naming a field it does not know.
func repositoryBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := httpx.DecodeStrict(http.MaxBytesReader(w, r.Body, 64<<10), v, ""); err != nil {
		repositoryJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

type repositoryView struct {
	repos.Repository
	AllowChanges     bool               `json:"allow_changes"` // also when off
	Submodules       bool               `json:"submodules"`    // also when off
	SubmoduleCommits []gitpkg.Submodule `json:"submodule_commits,omitempty"`
	Folders          []repos.Row        `json:"folders"`
}

func (h *Handler) repositoryView(id string) (repositoryView, error) {
	repo, err := h.repos.Get(id)
	if err != nil {
		return repositoryView{}, err
	}
	rows, err := h.repos.Rows(repo)
	if err != nil {
		return repositoryView{}, errors.New("the stacks cannot be read")
	}
	modules, err := h.repos.Submodules(id)
	if err != nil {
		return repositoryView{}, err
	}
	repo = repo.Redacted()
	repo.Found = nil
	return repositoryView{repo, repo.AllowChanges, repo.Submodules, modules, rows}, nil
}

func (h *Handler) apiRepositoryList(w http.ResponseWriter, _ *http.Request) {
	list, err := h.repos.List()
	if err != nil {
		repositoryError(w, err)
		return
	}
	out := make([]repos.Repository, 0, len(list))
	for _, repo := range list {
		repo = repo.Redacted()
		repo.Found = nil
		out = append(out, repo)
	}
	repositoryJSON(w, http.StatusOK, out)
}

func (h *Handler) apiRepository(w http.ResponseWriter, r *http.Request) {
	view, err := h.repositoryView(chi.URLParam(r, "id"))
	if err != nil {
		repositoryError(w, err)
		return
	}
	repositoryJSON(w, http.StatusOK, view)
}

func (h *Handler) apiRepositoryConnect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL          string `json:"url"`
		Branch       string `json:"branch"`
		Folder       string `json:"folder"`
		PollInterval string `json:"poll_interval"`
		Submodules   *bool  `json:"submodules"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	repo, err := h.connectRepository(r, repos.Spec(body))
	if err == nil {
		var view repositoryView
		if view, err = h.repositoryView(repo.ID); err == nil {
			repositoryJSON(w, http.StatusCreated, view)
			return
		}
	}
	repositoryError(w, err)
}

func (h *Handler) apiRepositorySync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UseRemote bool `json:"use_remote"`
	}
	if r.ContentLength != 0 && !repositoryBody(w, r, &body) {
		return
	}
	moved, err := h.syncRepository(r.Context(), chi.URLParam(r, "id"), body.UseRemote)
	if err != nil {
		repositoryError(w, err)
		return
	}
	repositoryJSON(w, http.StatusOK, map[string]any{"moved": append([]string{}, moved...)})
}

func (h *Handler) apiRepositoryRemove(w http.ResponseWriter, r *http.Request) {
	if err := h.repos.Remove(chi.URLParam(r, "id")); err != nil {
		repositoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) apiRepositoryAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Stacks []addRequest `json:"stacks"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := h.repos.Get(id); err != nil {
		repositoryError(w, err)
		return
	}
	if len(body.Stacks) == 0 {
		repositoryJSON(w, http.StatusBadRequest, map[string]string{"error": "stacks: is required"})
		return
	}
	repositoryJSON(w, http.StatusOK, map[string]any{"stacks": h.addStacks(r.Context(), id, body.Stacks)})
}

type switchView struct {
	Stack, Folder, Token    string
	EntryBefore, EntryAfter string
	Files                   []sourceDiff
}

func (h *Handler) compareSwitch(ctx context.Context, id, stack, folder string) (switchView, error) {
	if store.ValidateStackName(stack) != nil {
		return switchView{}, &repos.FieldError{Field: "stack", Problem: "no such stack can be read"}
	}
	c, err := h.repos.Compare(ctx, id, stack, folder)
	if err != nil {
		return switchView{}, err
	}
	return switchView{stack, folder, c.Token, c.EntryCurrent, c.EntryIncoming, diffSource(c.Current, c.Candidate, true)}, nil
}

func (h *Handler) apiRepositoryCompare(w http.ResponseWriter, r *http.Request) {
	view, err := h.compareSwitch(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("stack"), r.URL.Query().Get("folder"))
	if err != nil {
		repositoryError(w, err)
		return
	}
	repositoryJSON(w, http.StatusOK, map[string]any{"token": view.Token, "entrypoint": view.EntryBefore, "new_entrypoint": view.EntryAfter, "files": apiDiffs(view.Files)})
}

func (h *Handler) apiRepositorySwitch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Stack  string `json:"stack"`
		Folder string `json:"folder"`
		Token  string `json:"token"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	switch err := h.switchStack(w, r, chi.URLParam(r, "id"), body.Stack, body.Folder, body.Token); {
	case errors.Is(err, errResponded):
	case err != nil:
		repositoryError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// The pages.

type repositoryListData struct {
	pageData
	Repositories []repos.Repository
	Defaults     gitDefaults
}

type repositoryDetailData struct {
	pageData
	Repository repos.Repository
	Rows       []repos.Row
	Hosts      []targetChoice
	// Workspace names the stacks that can be switched.
	Workspace []string
	Every     string
	Interval  string
	Crumbs    []Crumb
	// Modules are the submodules at the repository's commit.
	Modules submodulesView
	// MayAllow is a browser session, which alone turns changes from Brine on.
	MayAllow bool
}

func (h *Handler) repositoryList(w http.ResponseWriter, r *http.Request) {
	list, err := h.repos.List()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for i := range list {
		list[i] = list[i].Redacted()
	}
	h.render(w, r, "repositories/index.html", &repositoryListData{pageData{Page: "stacks", ParentHref: "/stacks"}, list, h.gitDefaults()})
}

func (h *Handler) repositoryDetail(w http.ResponseWriter, r *http.Request) {
	repo, err := h.repos.Get(chi.URLParam(r, "id"))
	if errors.Is(err, repos.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, repos.ErrUnfinished) {
		http.Error(w, capitalize(err.Error()), http.StatusConflict)
		return
	}
	var rows []repos.Row
	var stacks []*store.Stack
	if err == nil {
		rows, err = h.repos.Rows(repo)
	}
	if err == nil {
		stacks, err = h.store.List()
	}
	if err != nil {
		http.Error(w, "The repository cannot be read", http.StatusInternalServerError)
		return
	}
	d := &repositoryDetailData{pageData: pageData{Page: "stacks", ParentHref: "/repositories"}, Repository: repo.Redacted(), Rows: rows, Hosts: h.repositoryHosts(), Every: strconv.Itoa(int(repo.Interval()/time.Minute)) + " min",
		Interval: cmp.Or(repo.PollInterval, defaultInterval), Crumbs: []Crumb{{Label: "Repositories", Href: "/repositories"}, {Label: repo.ID}}, MayAllow: auth.CookieAuthenticated(r)}
	d.Modules.List, d.Modules.Err = h.repos.Submodules(repo.ID)
	for _, st := range stacks {
		if st.Git == nil {
			d.Workspace = append(d.Workspace, st.Name)
		}
	}
	h.render(w, r, "repositories/detail.html", d)
}

// repositoryAlert shows a failed request on the page.
func (h *Handler) repositoryAlert(w http.ResponseWriter, err error) {
	_, message := repositoryFailure(err)
	h.renderAlert(w, "error", message)
}

func (h *Handler) repositoryConnect(w http.ResponseWriter, r *http.Request) {
	submodules := r.FormValue("submodules") == "on"
	repo, err := h.connectRepository(r, repos.Spec{URL: r.FormValue("url"), Branch: r.FormValue("branch"), Folder: r.FormValue("folder"), PollInterval: r.FormValue("poll_interval"), Submodules: &submodules})
	if err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/repositories/"+repo.ID)
}

func (h *Handler) repositorySync(w http.ResponseWriter, r *http.Request) {
	if _, err := h.syncRepository(r.Context(), chi.URLParam(r, "id"), r.FormValue("use_remote") != ""); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Refresh", "true")
}

func (h *Handler) repositoryRemove(w http.ResponseWriter, r *http.Request) {
	if err := h.repos.Remove(chi.URLParam(r, "id")); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/repositories")
}

// repositoryAdd adds the ticked rows of the page's table. Row i sends add=i,
// folder_i, name_i and host_i.
func (h *Handler) repositoryAdd(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid form data")
		return
	}
	var wanted []addRequest
	for _, i := range r.PostForm["add"] {
		wanted = append(wanted, addRequest{r.PostForm.Get("folder_" + i), r.PostForm.Get("name_" + i), r.PostForm.Get("host_" + i)})
	}
	if len(wanted) == 0 {
		h.renderAlert(w, "error", "Tick the folders to add")
		return
	}
	var failed []addResult
	for _, result := range h.addStacks(r.Context(), chi.URLParam(r, "id"), wanted) {
		if result.Error != "" {
			failed = append(failed, result)
		}
	}
	if len(failed) == 0 {
		w.Header().Set("HX-Refresh", "true")
		return
	}
	for _, f := range failed {
		h.renderAlert(w, "error", fmt.Sprintf("%s: %s", f.Name, f.Error))
	}
	if len(failed) < len(wanted) {
		h.renderAlert(w, "success", "The others were added; reload to see them.")
	}
}

func (h *Handler) repositorySwitchReview(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	view, err := h.compareSwitch(r.Context(), id, r.FormValue("stack"), r.FormValue("folder"))
	if err != nil {
		h.repositoryAlert(w, err)
		return
	}
	h.renderPartial(w, r, "repository-switch", map[string]any{"ID": id, "View": view})
}

func (h *Handler) repositorySwitch(w http.ResponseWriter, r *http.Request) {
	stack := r.FormValue("stack")
	switch err := h.switchStack(w, r, chi.URLParam(r, "id"), stack, r.FormValue("folder"), r.FormValue("token")); {
	case errors.Is(err, errResponded):
	case err != nil:
		h.repositoryAlert(w, err)
	default:
		w.Header().Set("HX-Redirect", "/stacks/"+stack)
	}
}
