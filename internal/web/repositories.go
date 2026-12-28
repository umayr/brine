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

// repositoryPages are the connected repositories, and the changes of their
// stacks that wait to be pushed.
type repositoryPages struct{ *Handler }

func (h *repositoryPages) routes(r router) {
	found := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next(w, r)
		}
	}
	// Cloning and fetching get the time creating a Git stack has.
	r.Post("/api/repositories", found(h.apiRepositoryConnect))
	r.Post("/web/repositories", found(h.repositoryConnect))
	r.long.Post("/api/repositories/{id}/sync", found(h.apiRepositorySync))
	r.long.Post("/api/repositories/{id}/stacks", found(h.apiRepositoryAdd))
	r.long.Post("/web/repositories/{id}/sync", found(h.repositorySync))
	r.long.Post("/web/repositories/{id}/stacks", found(h.repositoryAdd))
	r.long.Post("/api/repositories/{id}/place/review", found(h.apiRepositoryPlaceReview))
	r.long.Post("/api/repositories/{id}/place", found(h.apiRepositoryPlace))
	r.long.Post("/web/repositories/{id}/place/review", found(h.repositoryPlaceReview))
	r.long.Post("/web/repositories/{id}/place", found(h.repositoryPlace))
	r.short.Get("/repositories", found(h.repositoryList))
	r.short.Get("/repositories/{id}", found(h.repositoryDetail))
	r.short.Post("/web/repositories/{id}/remove", found(h.repositoryRemove))
	r.short.Post("/web/repositories/{id}/switch", found(h.repositorySwitchReview))
	r.short.Post("/web/repositories/{id}/switch/apply", found(h.repositorySwitch))
	r.short.Get("/api/repositories", found(h.apiRepositoryList))
	r.short.Get("/api/repositories/{id}", found(h.apiRepository))
	r.short.Delete("/api/repositories/{id}", found(h.apiRepositoryRemove))
	r.short.Get("/api/repositories/{id}/switch", found(h.apiRepositoryCompare))
	r.short.Post("/api/repositories/{id}/switch", found(h.apiRepositorySwitch))
	r.short.Post("/web/repositories/{id}/changes", h.repositoryAllowChanges)
	r.short.Put("/api/repositories/{id}/changes", h.apiRepositoryAllowChanges)
	r.short.Post("/web/stacks/{host}/{name}/change/discard", h.changeAct("", h.discardChange))
	r.short.Delete("/api/stacks/{host}/{name}/change", h.apiChangeAct(h.discardChange))
	r.short.Put("/api/stacks/{host}/{name}/change/files/{filename}", h.apiChangeAct(h.writeChange))
	r.short.Delete("/api/stacks/{host}/{name}/change/files/{filename}", h.apiChangeAct(h.deleteChange))
	// These fetch the repository.
	r.long.Get("/stacks/{host}/{name}/change", h.changePage)
	r.long.Post("/web/stacks/{host}/{name}/change/keep", h.changeAct("/change", h.keepChange))
	r.long.Post("/web/stacks/{host}/{name}/change/push", h.changeAct("", h.pushChange))
	r.long.Get("/api/stacks/{host}/{name}/change", h.apiChange)
	r.long.Post("/api/stacks/{host}/{name}/change/keep", h.apiChangeAct(h.keepChange))
	r.long.Post("/api/stacks/{host}/{name}/change/push", h.apiChangeAct(h.pushChange))
}

// Connected repositories: the pages and /api/repositories. Every route is the
// owner's, as a route that is not in auth's table is.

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

func (h *repositoryPages) connectRepository(r *http.Request, spec repos.Spec) (repos.Repository, error) {
	ctx, cancel := gitpkg.CreateContext(r.Context(), h.DeployTimeout)
	defer cancel()
	return h.Repos.Connect(ctx, spec)
}

// repositoryHosts are the targets a new stack can be given, Brine's own first.
func (h *repositoryPages) repositoryHosts() []targetChoice {
	choices := []targetChoice{{Name: h.hostName(hostdeploy.LocalHost)}}
	if h.Deploys.PairedOn() {
		for _, host := range h.fleet.dir.List() {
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
func (h *repositoryPages) addStacks(ctx context.Context, id string, wanted []addRequest) []addResult {
	hosts := h.repositoryHosts()
	out := make([]addResult, 0, len(wanted))
	for _, want := range wanted {
		result := addResult{Folder: want.Folder, Name: want.Name}
		switch {
		case !slices.ContainsFunc(hosts, func(c targetChoice) bool { return c.ID == want.Host }):
			result.Error = "host: that host is not paired"
		default:
			if _, err := h.Repos.Add(ctx, id, want.Folder, want.Name, want.Host, auth.By(ctx)); err != nil {
				_, result.Error = repositoryFailure(err)
			}
		}
		out = append(out, result)
	}
	return out
}

func (h *repositoryPages) syncRepository(ctx context.Context, id string, useRemote bool) ([]string, error) {
	if useRemote {
		if err := h.Repos.UseRemote(ctx, id); err != nil {
			return nil, err
		}
	}
	moved, err := h.Repos.Sync(ctx, id)
	var names []string
	for _, stack := range moved {
		h.RepositoryMoved(stack)
		if st, err := h.Stacks.Get(stack); err == nil {
			names = append(names, h.at(st))
		}
	}
	return names, err
}

func (h *repositoryPages) switchStack(w http.ResponseWriter, r *http.Request, id, stack, folder, token string) error {
	st, err := h.findAt(stack)
	if err != nil {
		return &repos.FieldError{Field: "stack", Problem: "no such stack can be read"}
	}
	// Whoever switches the source changed what a plan of the stack reads.
	if st.Git == nil {
		made, ok := h.changing(w, r, st.ID)
		if !ok {
			return errResponded
		}
		defer made()
	}
	return h.Repos.Switch(r.Context(), id, st.ID, folder, token)
}

var errResponded = errors.New("already answered")

// fetchRepository fetches the repository a stack was added from, so that a
// person's pull is not left with what the last poll saw.
func (h *repositoryPages) fetchRepository(ctx context.Context, stack *store.Stack) error {
	if stack.Git == nil || stack.Git.Repository == "" {
		return nil
	}
	_, err := h.Repos.Fetch(ctx, stack.Git.Repository)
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

func (h *repositoryPages) repositoryView(id string) (repositoryView, error) {
	repo, err := h.Repos.Get(id)
	if err != nil {
		return repositoryView{}, err
	}
	rows, err := h.Repos.Rows(repo, h.at)
	if err != nil {
		return repositoryView{}, errors.New("the stacks cannot be read")
	}
	modules, err := h.Repos.Submodules(id)
	if err != nil {
		return repositoryView{}, err
	}
	repo = repo.Redacted()
	repo.Found = nil
	return repositoryView{repo, repo.AllowChanges, repo.Submodules, modules, rows}, nil
}

func (h *repositoryPages) apiRepositoryList(w http.ResponseWriter, _ *http.Request) {
	list, err := h.Repos.List()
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

func (h *repositoryPages) apiRepository(w http.ResponseWriter, r *http.Request) {
	view, err := h.repositoryView(chi.URLParam(r, "id"))
	if err != nil {
		repositoryError(w, err)
		return
	}
	repositoryJSON(w, http.StatusOK, view)
}

func (h *repositoryPages) apiRepositoryConnect(w http.ResponseWriter, r *http.Request) {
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

func (h *repositoryPages) apiRepositorySync(w http.ResponseWriter, r *http.Request) {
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

func (h *repositoryPages) apiRepositoryRemove(w http.ResponseWriter, r *http.Request) {
	if err := h.Repos.Remove(chi.URLParam(r, "id")); err != nil {
		repositoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *repositoryPages) apiRepositoryAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Stacks []addRequest `json:"stacks"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := h.Repos.Get(id); err != nil {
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

func (h *repositoryPages) compareSwitch(ctx context.Context, id, stack, folder string) (switchView, error) {
	st, err := h.findAt(stack)
	if err != nil {
		return switchView{}, &repos.FieldError{Field: "stack", Problem: "no such stack can be read"}
	}
	c, err := h.Repos.Compare(ctx, id, st.ID, folder)
	if err != nil {
		return switchView{}, err
	}
	return switchView{stack, folder, c.Token, c.EntryCurrent, c.EntryIncoming, diffSource(c.Current, c.Candidate, true)}, nil
}

func (h *repositoryPages) apiRepositoryCompare(w http.ResponseWriter, r *http.Request) {
	view, err := h.compareSwitch(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("stack"), r.URL.Query().Get("folder"))
	if err != nil {
		repositoryError(w, err)
		return
	}
	repositoryJSON(w, http.StatusOK, map[string]any{"token": view.Token, "entrypoint": view.EntryBefore, "new_entrypoint": view.EntryAfter, "files": apiDiffs(view.Files)})
}

func (h *repositoryPages) apiRepositorySwitch(w http.ResponseWriter, r *http.Request) {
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
	// Workspace are the stacks that can be switched, and Labels names each stack
	// of the rows by its "host/name".
	Workspace []stackLink
	Labels    map[string]string
	Every     string
	Interval  string
	Crumbs    []Crumb
	// Modules are the submodules at the repository's commit.
	Modules submodulesView
	// MayAllow is a browser session, which alone turns changes from Brine on.
	MayAllow bool
}

func (h *repositoryPages) repositoryList(w http.ResponseWriter, r *http.Request) {
	list, err := h.Repos.List()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for i := range list {
		list[i] = list[i].Redacted()
	}
	h.render(w, "repositories/index.html", &repositoryListData{h.head(r, "repositories").under("/stacks"), list, h.gitDefaults()})
}

func (h *repositoryPages) repositoryDetail(w http.ResponseWriter, r *http.Request) {
	repo, err := h.Repos.Get(chi.URLParam(r, "id"))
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
	labels := map[string]string{}
	if err == nil {
		rows, err = h.Repos.Rows(repo, func(st *store.Stack) string {
			labels[h.at(st)] = h.label(st)
			return h.at(st)
		})
	}
	if err == nil {
		stacks, err = h.Stacks.List()
	}
	if err != nil {
		http.Error(w, "The repository cannot be read", http.StatusInternalServerError)
		return
	}
	d := &repositoryDetailData{pageData: h.head(r, "repositories").under("/repositories"), Repository: repo.Redacted(), Rows: rows, Hosts: h.repositoryHosts(), Every: strconv.Itoa(int(repo.Interval()/time.Minute)) + " min",
		Interval: cmp.Or(repo.PollInterval, defaultInterval), Crumbs: []Crumb{{Label: "Repositories", Href: "/repositories"}, {Label: repo.ID}}, MayAllow: auth.CookieAuthenticated(r)}
	d.Labels = labels
	d.Modules.List, d.Modules.Err = h.Repos.Submodules(repo.ID)
	for _, st := range stacks {
		if st.Git == nil {
			d.Workspace = append(d.Workspace, h.link(st))
		}
	}
	h.render(w, "repositories/detail.html", d)
}

// repositoryAlert shows a failed request on the page.
func (h *repositoryPages) repositoryAlert(w http.ResponseWriter, err error) {
	_, message := repositoryFailure(err)
	h.renderAlert(w, "error", message)
}

func (h *repositoryPages) repositoryConnect(w http.ResponseWriter, r *http.Request) {
	submodules := r.FormValue("submodules") == "on"
	repo, err := h.connectRepository(r, repos.Spec{URL: r.FormValue("url"), Branch: r.FormValue("branch"), Folder: r.FormValue("folder"), PollInterval: r.FormValue("poll_interval"), Submodules: &submodules})
	if err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/repositories/"+repo.ID)
}

func (h *repositoryPages) repositorySync(w http.ResponseWriter, r *http.Request) {
	if _, err := h.syncRepository(r.Context(), chi.URLParam(r, "id"), r.FormValue("use_remote") != ""); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Refresh", "true")
}

func (h *repositoryPages) repositoryRemove(w http.ResponseWriter, r *http.Request) {
	if err := h.Repos.Remove(chi.URLParam(r, "id")); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	w.Header().Set("HX-Redirect", "/repositories")
}

// repositoryAdd adds the ticked rows of the page's table. Row i sends add=i,
// folder_i, name_i and host_i.
func (h *repositoryPages) repositoryAdd(w http.ResponseWriter, r *http.Request) {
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

func (h *repositoryPages) repositorySwitchReview(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	view, err := h.compareSwitch(r.Context(), id, r.FormValue("stack"), r.FormValue("folder"))
	if err != nil {
		h.repositoryAlert(w, err)
		return
	}
	h.render(w, "repository-switch", map[string]any{"ID": id, "View": view})
}

func (h *repositoryPages) repositorySwitch(w http.ResponseWriter, r *http.Request) {
	stack := r.FormValue("stack")
	switch err := h.switchStack(w, r, chi.URLParam(r, "id"), stack, r.FormValue("folder"), r.FormValue("token")); {
	case errors.Is(err, errResponded):
	case err != nil:
		h.repositoryAlert(w, err)
	default:
		w.Header().Set("HX-Redirect", stackHref(stack))
	}
}
