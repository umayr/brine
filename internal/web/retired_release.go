package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
)

// retiredBinding is the stack page's review of a stack bound to an old HTTPS
// target: what the binding says, and whether this person may release it.
type retiredBinding struct {
	Target, Phase, Commit string
	// Open names a request or source sync with no verified outcome, which
	// keeps the binding: Brine does not start with one, so it is only shown.
	Open string
	// Owner is set for the owner's browser session, the only one offered the
	// release. Digest binds the confirmation to the binding shown.
	Owner  bool
	Digest string
}

// retiredBindingDigest binds a release to the stack and every field of its
// binding, so a binding that changed after the review is not released.
func retiredBindingDigest(name string, p store.RemoteGitPolicy) string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(append([]byte("release-https-binding\x00"+name+"\x00"), b...))
	return hex.EncodeToString(h[:])
}

func (h *Handler) retiredBindingFor(r *http.Request, stack *store.Stack) *retiredBinding {
	p := stack.RemoteGit
	if p == nil {
		return nil
	}
	v := &retiredBinding{Target: p.Host, Phase: p.Phase, Commit: p.Commit, Owner: h.migrationOwner(r), Digest: retiredBindingDigest(stack.Name, *p)}
	switch {
	case p.Request != "":
		v.Open = "Git deploy request " + p.Request
	case p.SourceSync != "":
		v.Open = "source sync request " + p.SourceSync
	}
	return v
}

// releaseRetiredBinding ends a stack's binding to an old HTTPS target, which
// the owner reviewed on the stack's page and confirmed with the stack's name.
// The stack becomes an ordinary stack on this machine, which can then be given
// a paired host the usual way. Nothing is deployed, sent or removed; the
// binding is kept on the stack as it was, so its history stays readable.
func (h *Handler) releaseRetiredBinding(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.migrationOwner(r) {
		http.Error(w, "Owner browser session required", http.StatusForbidden)
		return
	}
	if !brokerForm(r, w, "confirm", "review") {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, ok := h.admitStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	releaser, ok := h.store.(store.RemoteGitReleaser)
	stack, err := h.store.Get(name)
	if !ok || err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	v := h.retiredBindingFor(r, stack)
	switch {
	case v == nil:
		h.renderAlert(w, "error", "This stack is not bound to an old HTTPS target. Nothing was changed.")
		return
	case v.Open != "":
		h.renderAlert(w, "error", "The binding's "+v.Open+" has no verified outcome, so the binding is kept. Nothing was changed.")
		return
	case subtle.ConstantTimeCompare([]byte(r.PostForm.Get("review")), []byte(v.Digest)) != 1:
		h.renderAlert(w, "error", "The binding changed since it was shown. Nothing was changed. Reload the page and check it again.")
		return
	case r.PostForm.Get("confirm") != name:
		h.renderAlert(w, "error", "Type the stack name exactly to confirm. Nothing was changed.")
		return
	}
	lease, release, leased := h.auth.SubmissionLease(r)
	if !leased || lease.Err() != nil {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	defer release()
	if err := releaser.ReleaseRemoteGit(name, *stack.RemoteGit); err != nil {
		h.renderAlert(w, "error", "The binding changed or could not be saved, so it is kept. Nothing was changed. Reload the page and check it again.")
		return
	}
	log.Printf("stack %s: %s released its binding to the old HTTPS target %s; nothing was deployed", name, h.auth.User(r), v.Target)
	// The page then shows the ordinary stack, and that the binding was released.
	w.Header().Set("HX-Refresh", "true")
	h.renderAlert(w, "success", "The stack is no longer bound to "+v.Target+". Its containers on "+v.Target+" are left as they are; it now deploys to this machine unless you give it a paired host. Nothing was deployed.")
}
