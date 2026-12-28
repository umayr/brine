package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// gitRemoteStack admits a request to take the remote's version of a Git stack:
// the owner, signed in with a browser session, holding the stack's lock.
func (h *editorPages) gitRemoteStack(w http.ResponseWriter, r *http.Request) (stack *store.Stack, repo string, unlock func(), ok bool) {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Only the owner, signed in with a browser session, can do this", http.StatusForbidden)
		return nil, "", nil, false
	}
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, name)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return nil, "", nil, false
	}
	stack, err := h.Stacks.Get(id)
	if err == nil && stack.Git != nil {
		repo, err = h.Stacks.RepoDir(id)
	}
	if err != nil || stack.Git == nil {
		unlock()
		h.renderAlert(w, "error", "Stack not found or not git-backed")
		return nil, "", nil, false
	}
	// Its checkout is Brine's own copy; the repository takes a replaced branch.
	if stack.Git.Repository != "" {
		unlock()
		h.renderAlert(w, "error", "This stack was added from a repository; take its remote's version there")
		return nil, "", nil, false
	}
	return stack, repo, unlock, true
}

// stackGitRemoteReview shows what taking the remote's version would give up.
func (h *editorPages) stackGitRemoteReview(w http.ResponseWriter, r *http.Request) {
	stack, repo, unlock, ok := h.gitRemoteStack(w, r)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	review, err := h.Git.ReviewRemote(ctx, repo, stack.Git.Branch)
	if err != nil {
		h.renderAlert(w, "error", "The remote's version cannot be used: "+err.Error())
		return
	}
	h.render(w, "git-remote", map[string]any{"Stack": stack.Name, "Review": review, "AutoDeploy": stack.Git.AutoDeploy})
}

// stackGitRemoteApply takes the remote's version that was reviewed. It deploys
// nothing, and turns Git auto-deploy off so that the next pass does not either.
func (h *editorPages) stackGitRemoteApply(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		h.renderAlert(w, "error", "Invalid form data. Nothing was changed.")
		return
	}
	stack, repo, unlock, ok := h.gitRemoteStack(w, r)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	// The checkout is replaced, by this person.
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	paused := false
	commit, err := h.Git.UseRemote(gitpkg.SourceContext(ctx, stack.Git), repo, stack.Git.Branch, r.PostFormValue("token"), func() error {
		if !stack.Git.AutoDeploy {
			return nil
		}
		if err := h.Deploys.PauseAutoDeploy(stack.ID); err != nil {
			return errors.New("Git auto-deploy could not be turned off. Nothing was changed")
		}
		paused = true
		return nil
	})
	if err != nil {
		h.renderAlert(w, "error", "The checkout was not replaced: "+err.Error())
		return
	}
	// The button that sent this is replaced by the answer, so its own event
	// never reaches the page's Git state.
	w.Header().Set("HX-Trigger", "git-refresh")
	message := "The checkout is now at the remote's " + commit + ". Nothing was deployed."
	if paused {
		message += " Git auto-deploy is off."
	}
	if err := h.Stacks.UpdateGitStatus(stack.ID, commit, "", time.Now()); err != nil {
		h.renderAlert(w, "warning", message+" The sync status could not be saved.")
		return
	}
	h.renderAlert(w, "success", message)
}
