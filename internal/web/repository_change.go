package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/store"
)

// The pending change of a stack that was added from a repository: what the
// editor and the API type into it, its review and its push. Every route is the
// owner's.

// changeInput is what a request about a change may hold.
type changeInput struct {
	Token   string  `json:"token"`
	Message string  `json:"message"`
	Content *string `json:"content"`
}

// changeEdit does one thing to the change of st, whose lock is held until
// release is called.
type changeEdit func(ctx context.Context, r *http.Request, st *store.Stack, in changeInput, release func()) error

var (
	errNotOfRepository = errors.New("this stack was not added from a repository")
	errStaleFile       = errors.New("the file changed or cannot be read; nothing was saved")
	errNoContent       = errors.New("content: is required")
	errChangeLost      = errors.New("the push did not arrive: the branch does not have the commit. The change is still pending")
	errChangeTaken     = errors.New("the remote took the commit, but it could not be fetched yet. The stack moves with the next check of the repository")
)

// changeError is the status and words of a failed request about a change.
func changeError(err error) (int, string) {
	var refused *gitpkg.Refused
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, repos.ErrChangesOff):
		status = http.StatusForbidden
	case errors.Is(err, repos.ErrNoChange), errors.Is(err, fs.ErrNotExist), errors.Is(err, store.ErrStackNotFound):
		status = http.StatusNotFound
	case errors.Is(err, errNotOfRepository), errors.Is(err, errNoContent):
		status = http.StatusBadRequest
	case errors.Is(err, errStaleFile):
		status = http.StatusPreconditionFailed
	case errors.Is(err, repos.ErrUnsettled), errors.Is(err, gitpkg.ErrReviewStale), errors.Is(err, gitpkg.ErrConflict),
		errors.Is(err, gitpkg.ErrNothingToCommit), errors.Is(err, errChangeLost), errors.As(err, &refused):
		status = http.StatusConflict
	}
	return status, sentence(store.RedactURLs(err.Error()))
}

// changedStack is a stack that was added from a repository.
func (h *repositoryPages) changedStack(r *http.Request) (*store.Stack, error) {
	st, err := h.stackNamed(r)
	if err != nil {
		return nil, store.ErrStackNotFound
	}
	if st.Git == nil || st.Git.Repository == "" {
		return nil, errNotOfRepository
	}
	return st, nil
}

// editChange runs edit under the stack's lock. A request that gave up waiting
// for the lock has been answered, and is errResponded.
func (h *repositoryPages) editChange(w http.ResponseWriter, r *http.Request, in changeInput, edit changeEdit) error {
	found, err := h.changedStack(r)
	if err != nil {
		return err
	}
	unlock, admitted := h.admitStack(w, r, found.ID)
	if !admitted {
		return errResponded
	}
	release := sync.OnceFunc(unlock)
	defer release()
	// Read again now that it is held, by ID: the address may name another by now.
	st, err := h.Stacks.Get(found.ID)
	if err != nil {
		return store.ErrStackNotFound
	}
	if st.Git == nil || st.Git.Repository == "" {
		return errNotOfRepository
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	return edit(ctx, r, st, in, release)
}

func (h *repositoryPages) discardChange(_ context.Context, _ *http.Request, st *store.Stack, _ changeInput, _ func()) error {
	return h.Repos.Discard(st)
}

func (h *repositoryPages) keepChange(ctx context.Context, _ *http.Request, st *store.Stack, in changeInput, _ func()) error {
	return h.Repos.Keep(ctx, st, in.Token)
}

func (h *repositoryPages) writeChange(ctx context.Context, r *http.Request, st *store.Stack, in changeInput, _ func()) error {
	file := routeFilename(r)
	if in.Content == nil {
		return errNoContent
	}
	if base := strings.Trim(r.Header.Get("If-Match"), `"`); base != "" {
		now, err := h.editor.editorReadFile(st.ID, file)
		if err != nil || store.ContentHash([]byte(now)) != base {
			return errStaleFile
		}
	}
	return h.Repos.WriteFile(ctx, st, file, *in.Content, auth.By(r.Context()))
}

func (h *repositoryPages) deleteChange(ctx context.Context, r *http.Request, st *store.Stack, _ changeInput, _ func()) error {
	return h.Repos.DeleteFile(ctx, st, routeFilename(r), auth.By(r.Context()))
}

// pushChange pushes the change and brings the stack to the commit, as any fetch
// would. Without an error the push arrived.
func (h *repositoryPages) pushChange(ctx context.Context, _ *http.Request, st *store.Stack, in changeInput, release func()) error {
	err := h.Repos.Push(ctx, st, in.Token, in.Message)
	if err != nil && !errors.Is(err, gitpkg.ErrPushUnknown) {
		return err
	}
	// The sync takes the locks of the repository's stacks, this one's too.
	release()
	_, _ = h.syncRepository(ctx, st.Git.Repository, false)
	switch left, readErr := h.Repos.Change(st); {
	case errors.Is(readErr, repos.ErrNoChange):
		return nil
	case readErr != nil:
		return readErr
	case left.Lost:
		return errChangeLost
	case left.Sent == "": // it arrived, and somebody already typed the next one
		return nil
	case left.Taken:
		return errChangeTaken
	}
	return fmt.Errorf("%w. Nothing is pushed again before the remote has said whether it has the commit", gitpkg.ErrPushUnknown)
}

// The pages.

// changeAct answers a button of the review page. On success the browser goes to
// the page to below the stack's.
func (h *repositoryPages) changeAct(to string, edit changeEdit) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in := changeInput{Token: r.PostFormValue("token"), Message: r.PostFormValue("message")}
		err := h.editChange(w, r, in, edit)
		var refused *gitpkg.Refused
		switch {
		case errors.Is(err, errResponded):
		case err == nil:
			w.Header().Set("HX-Redirect", stackHref(addressed(r))+to)
		case errors.Is(err, gitpkg.ErrPushUnknown), errors.Is(err, errChangeTaken):
			w.Header().Set("HX-Refresh", "true") // the page says it, and offers a check
		case errors.As(err, &refused):
			_, why := changeError(err)
			h.renderAlert(w, "error", why+". Nothing was changed.")
		default:
			_, why := changeError(err)
			h.renderAlert(w, "error", why)
		}
	}
}

type changeData struct {
	pageData
	Ref        string // the stack's "host/name"
	Stack      *store.Stack
	Change     repos.Change
	By         string
	Files      []draftFile
	Token      string
	Message    string
	AutoDeploy bool
	Conflict   bool
	// Error is why there is nothing to review.
	Error string
	None  bool // there is no change
}

func (h *repositoryPages) changePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	release, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	st, err := h.changedStack(r)
	// The change and the repository are kept apart from the stack.
	release()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	d := &changeData{Ref: addressed(r), pageData: h.head(r, "stacks").under(stackHref(addressed(r))),
		Stack: st, Message: repos.DefaultMessage(st.Name), AutoDeploy: st.Git.AutoDeploy}
	review, err := h.reviewChange(ctx, st, &d.Change)
	if err == nil {
		d.Files, d.Token, d.Conflict = changedFiles(review), review.Token, review.Conflict()
	}
	var by []string
	for _, who := range d.Change.By {
		by = append(by, h.nameOf(who))
	}
	d.By, d.None = strings.Join(by, ", "), errors.Is(err, repos.ErrNoChange)
	if err != nil {
		_, d.Error = changeError(err)
	}
	d.pageData = d.pageData.showing(d.Ref, st.ID)
	h.render(w, "stacks/change.html", d)
}

// reviewChange reads the change into c, and what a push of it would commit.
func (h *repositoryPages) reviewChange(ctx context.Context, st *store.Stack, c *repos.Change) (review *gitpkg.FilesReview, err error) {
	if *c, err = h.Repos.Change(st); err != nil {
		return nil, err
	}
	return h.Repos.Review(ctx, st)
}

// changedFiles are the review's files as a draft's are shown.
func changedFiles(review *gitpkg.FilesReview) []draftFile {
	before, after := map[string]string{}, map[string]string{}
	how := map[string]gitpkg.FileDifference{}
	for _, f := range review.Files {
		if !f.New && f.Before != f.After { // else it is an empty file that is deleted
			before[f.Path] = f.Before
		}
		after[f.Path], how[f.Path] = f.After, f
	}
	files := draftFiles(before, after)
	for i, f := range files {
		files[i].New, files[i].Deleted, files[i].Conflict = how[f.Path].New, how[f.Path].Delete, how[f.Path].Conflict
	}
	return files
}

func (h *repositoryPages) repositoryAllowChanges(w http.ResponseWriter, r *http.Request) {
	if err := h.allowChanges(r, r.PostFormValue("allow_changes") != ""); err != nil {
		h.repositoryAlert(w, err)
		return
	}
	h.renderAlert(w, "success", "Saved")
}

var errOwnerSession = errors.New("only the owner, signed in with a browser session, can do this")

func (h *repositoryPages) allowChanges(r *http.Request, on bool) error {
	switch {
	case !auth.IsOwner(r) || !auth.CookieAuthenticated(r):
		return errOwnerSession
	}
	return h.Repos.SetAllowChanges(chi.URLParam(r, "id"), on)
}

// The API.

func (h *repositoryPages) apiRepositoryAllowChanges(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Allow *bool `json:"allow_changes"`
	}
	if !repositoryBody(w, r, &body) {
		return
	}
	if body.Allow == nil {
		repositoryJSON(w, http.StatusBadRequest, map[string]string{"error": "allow_changes: is required"})
		return
	}
	if err := h.allowChanges(r, *body.Allow); err != nil {
		repositoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiChangeAct answers an API request that edits a change.
func (h *repositoryPages) apiChangeAct(edit changeEdit) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in changeInput
		if r.ContentLength != 0 {
			if err := httpx.DecodeStrict(http.MaxBytesReader(w, r.Body, 32<<20), &in, ""); err != nil {
				repositoryJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		switch err := h.editChange(w, r, in, edit); {
		case errors.Is(err, errResponded):
		case err != nil:
			status, why := changeError(err)
			if status == http.StatusBadGateway && chi.URLParam(r, "filename") != "" {
				status = http.StatusBadRequest // no remote was asked: the name or the text is refused
			}
			repositoryJSON(w, status, map[string]string{"error": why})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func (h *repositoryPages) apiChange(w http.ResponseWriter, r *http.Request) {
	type file struct {
		Path     string   `json:"path"`
		Change   string   `json:"change"`
		Conflict bool     `json:"conflict,omitempty"`
		Note     string   `json:"note,omitempty"`
		Lines    []string `json:"lines,omitempty"`
	}
	var out struct {
		// State is pending, conflict, or unknown for a push that is not settled.
		State   string    `json:"state"`
		By      []string  `json:"by"`
		At      time.Time `json:"at"`
		Lost    bool      `json:"lost,omitempty"`
		Token   string    `json:"token,omitempty"`
		Message string    `json:"message,omitempty"`
		Files   []file    `json:"files,omitempty"`
	}
	err := h.editChange(w, r, changeInput{}, func(ctx context.Context, _ *http.Request, st *store.Stack, _ changeInput, release func()) error {
		release()
		var c repos.Change
		review, err := h.reviewChange(ctx, st, &c)
		out.State, out.By, out.At, out.Lost = "pending", append([]string{}, c.By...), c.At, c.Lost
		if errors.Is(err, repos.ErrUnsettled) {
			out.State = "unknown"
			return nil
		}
		if err != nil {
			return err
		}
		if review.Conflict() {
			out.State = "conflict"
		}
		out.Token, out.Message = review.Token, repos.DefaultMessage(st.Name)
		for _, f := range changedFiles(review) {
			v := file{Path: f.Path, Change: f.How(), Conflict: f.Conflict, Note: f.Unshown}
			for _, l := range f.Lines {
				v.Lines = append(v.Lines, l.Prefix+l.Text)
			}
			out.Files = append(out.Files, v)
		}
		return nil
	})
	if errors.Is(err, errResponded) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		status, why := changeError(err)
		repositoryJSON(w, status, map[string]string{"error": why})
		return
	}
	repositoryJSON(w, http.StatusOK, out)
}

// changeAlert is what the stack's page says of its pending change, or nil.
func (h *repositoryPages) changeAlert(st *store.Stack) *stackAlert {
	c, err := h.Repos.Change(st)
	if errors.Is(err, repos.ErrNoChange) {
		return nil
	}
	a := &stackAlert{Level: levelWaiting, ID: "stack-change", Text: "Change not pushed", At: c.At,
		Why: "Plans and deploys use the repository's files until it is pushed."}
	switch {
	case err != nil:
		a.Level, a.Text, a.Why = levelUnknown, "Pending change not readable", sentence(err.Error())
	case c.Taken:
		a.Text, a.Why = "Pushed, not fetched yet", "Plans and deploys use the repository's files until the change is fetched."
	case c.Sent != "":
		a.Level, a.Text, a.Why = levelUnknown, "Push outcome unknown", "Whether the pushed change arrived is not known. "+a.Why
	case c.Lost:
		a.Level, a.Text = levelWrong, "Push did not arrive"
	}
	return a
}

// The editor.

// pending is what the editor shows in place of the repository's files. on is
// false for a stack that has no such change to type into.
func (h *repositoryPages) pending(st *store.Stack) (c repos.Change, on bool, err error) {
	if !h.Repos.AllowsChanges(st) {
		return c, false, nil
	}
	if c, err = h.Repos.Change(st); errors.Is(err, repos.ErrNoChange) {
		err = nil
	}
	return c, true, err
}

// pendingList is the stack's files with those of the change.
func pendingList(files []string, c repos.Change) []string {
	for name, f := range c.Files {
		at := slices.Index(files, name)
		switch {
		case f.Deleted && at >= 0:
			files = slices.Delete(files, at, at+1)
		case !f.Deleted && at < 0:
			files = append(files, name)
			slices.Sort(files)
		}
	}
	return files
}

// pendingEdit makes an edit in the editor part of the stack's change, where that
// is where its edits go, and answers with a way to to. done is false where the
// edit is the source's, as a workspace stack's is.
func (h *repositoryPages) pendingEdit(w http.ResponseWriter, r *http.Request, to string, edit func(st *store.Stack, by string) error) (done bool) {
	st, err := h.stackNamed(r)
	if err != nil || !h.Repos.AllowsChanges(st) {
		return false
	}
	if err := edit(st, auth.By(r.Context())); err != nil {
		h.renderAlert(w, "error", sentence(err.Error()))
		return true
	}
	w.Header().Set("HX-Redirect", to)
	return true
}

// draftCopy is what a check of text typed for one of the stack's files is made
// on: the stack's folder, with its change.
func (h *repositoryPages) draftCopy(ctx context.Context, st *store.Stack, file string) (*dill.Copy, error) {
	c, on, err := h.pending(st)
	if err != nil {
		return nil, err
	}
	if !on {
		return h.Agent.Dill().Copy(ctx, filepath.Join(filepath.Dir(st.PklPath), file))
	}
	copied, err := h.Agent.Dill().Copy(ctx, st.PklPath)
	if err != nil {
		return nil, err
	}
	for name, f := range c.Files {
		if err := copied.Replace(name, f.Text, f.Deleted); err != nil {
			copied.Close()
			return nil, err
		}
	}
	copied.Check(file)
	return copied, nil
}
