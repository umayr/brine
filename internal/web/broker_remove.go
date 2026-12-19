package web

import (
	"bytes"
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/legacybroker"
)

// brokerRemove removes a stack the retired broker still protects: the reviewed
// Dill down, confirmed by reading the engine, then the broker's registrations
// recorded as removed so the stack stops counting as protected, then the stack
// itself, as Delete does. Volumes and images are kept. The record comes before
// the delete: if the delete fails the stack is an ordinary one that Delete can
// remove, and if the record fails the stack is still here to try again.
func (h *Handler) brokerRemove(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.migrationOwner(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	if !brokerForm(r, w, "confirm", "review") {
		http.Error(w, "Invalid removal", http.StatusBadRequest)
		return
	}
	name := chi.URLParam(r, "name")
	unlock, ok := h.admitStack(w, r, name)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	d, _, ok := h.brokerMigrationReviewFor(ctx, name)
	if !ok {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	if len(d.RemoveBlocked) > 0 || len(d.Registrations) == 0 {
		h.renderAlert(w, "error", "This stack cannot be removed here:\n"+strings.Join(d.RemoveBlocked, "\n")+"\nNothing was removed.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("review")), []byte(d.RemoveDigest)) != 1 {
		h.renderAlert(w, "error", "The review changed since it was shown. Nothing was removed. Reload the review and check it again.")
		return
	}
	if r.PostForm.Get("confirm") != name {
		h.renderAlert(w, "error", "Type the stack name exactly to confirm. Nothing was removed.")
		return
	}
	lease, release, leased := h.auth.SubmissionLease(r)
	if !leased || lease.Err() != nil {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	defer release()
	stack, err := h.store.Get(name)
	if err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	var out bytes.Buffer
	downErr := h.agent.Dill().Down(ctx, stack.PklPath, &out)
	if downErr != nil {
		log.Printf("broker removal: down of %q reported: %v", name, downErr)
	}
	if !h.removalFinished(ctx, name, downErr) {
		h.renderAlert(w, "error", "Removing the containers failed or could not be confirmed, so the stack was kept. Nothing else was changed.")
		return
	}
	record := legacybroker.Record{Stack: name, Actor: h.auth.User(r), At: time.Now().UTC(), Removed: true}
	if err := h.brokerMigrations.Save(d.Registrations, record); err != nil {
		h.renderAlert(w, "error", "The containers were removed, but the removal could not be recorded, so the stack was kept. Run the removal again to finish.")
		return
	}
	if err := h.store.Delete(name); err != nil {
		h.renderAlert(w, "error", "The containers were removed and the stack is no longer protected, but the stack itself could not be deleted. Delete it from the stack page.")
		return
	}
	d.Removed = true
	// The stack's page is gone: htmx follows this to the stack list. The body
	// below is the answer for a client that does not.
	w.Header().Set("HX-Redirect", "/stacks")
	w.Header().Set("HX-Retarget", "#broker-migration")
	w.Header().Set("HX-Reswap", "innerHTML")
	h.renderPartial(w, r, "broker-migration", d)
}
