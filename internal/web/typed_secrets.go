package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// typedSecretBody bounds the form: every byte of a value may arrive as three
// characters, and a newline as the six of an encoded CRLF.
const typedSecretBody = 6*secretfiles.MaxValue + 4096

const typedSecretTimeout = time.Minute

// typedSecret writes a value the owner typed to the stack's host, or removes
// that entry. The value is in no answer, log, address or record: keep every
// error here free of what the request held.
func (h *secretPages) typedSecret(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Browser authentication required", http.StatusForbidden)
		return
	}
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, ok := h.admitStack(w, r, id)
	if !ok {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack unavailable", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, typedSecretBody)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		http.Error(w, "Invalid request. Nothing was written.", http.StatusBadRequest)
		return
	}
	for k, v := range r.PostForm {
		switch k {
		case "_csrf", "_stack", "revision", "action", "name", "value":
			if len(v) == 1 {
				continue
			}
		}
		http.Error(w, "Invalid fields. Nothing was written.", http.StatusBadRequest)
		return
	}
	action, secret := r.PostForm.Get("action"), r.PostForm.Get("name")
	revision, err := strconv.ParseInt(r.PostForm.Get("revision"), 10, 64)
	if err != nil || revision < 0 || !secretfiles.ValidName(secret) || (action != "save" && action != "remove") {
		http.Error(w, "Invalid request. Nothing was written.", http.StatusBadRequest)
		return
	}
	if why := secretsNameRefused(name); why != "" {
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	// A browser sends CRLF for each newline.
	value := []byte(strings.ReplaceAll(r.PostForm.Get("value"), "\r\n", "\n"))
	defer clear(value)
	if action == "save" && (len(value) == 0 || len(value) > secretfiles.MaxValue) {
		h.answerTyped(w, r, id, http.StatusBadRequest, "error", "A value is 1 to 65536 bytes. Nothing was written.")
		return
	}
	// A value typed over a binding takes away what the owner gave the stack. At
	// this revision there is none, or the write is refused.
	if action == "save" && !mayOf(r).CanOwn() {
		bound, err := h.Secrets.Store.Load(id)
		if b, ok := bound.Bindings[secret]; err != nil || bound.Revision != revision || ok && !b.Typed() {
			h.answerTyped(w, r, id, http.StatusConflict, "error", "That secret is bound to a provider, or changed elsewhere. Nothing was written.")
			return
		}
	}
	session, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	defer release()
	if session.Err() != nil {
		http.Error(w, "Session unavailable", http.StatusForbidden)
		return
	}
	host, deploys := h.Deploys.Host(stack)
	if !deploys {
		h.answerTyped(w, r, id, http.StatusConflict, "error", "Brine cannot write to this stack's host. Nothing was written.")
		return
	}
	made, ok := h.changing(w, r, id)
	if !ok {
		return
	}
	defer made()
	audit.NoteTarget(r.Context(), host, name, "")
	note := func() { audit.NoteObject(r.Context(), name+"/"+secret) }

	if action == "remove" {
		audit.NoteOption(r.Context(), "remove")
		if err := h.Secrets.Store.RemoveTyped(id, secret, revision, h.Auth.User(r)); err != nil {
			h.answerTyped(w, r, id, http.StatusConflict, "error", "Not removed. Reload and try again.")
			return
		}
		note()
		h.answerTyped(w, r, id, http.StatusOK, "success", "Removed "+secret+". Its file goes at the next Plan or Deploy.")
		return
	}

	// As the panel names it.
	where := h.machineName(r.Context())
	if stack.Host != "" {
		where = h.hostName(stack.Host)
	}
	// Once admitted the write is seen to its answer, whatever the browser does.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), typedSecretTimeout)
	defer cancel()
	err = h.Deploys.TypeSecret(ctx, stack, secret, revision, h.Auth.User(r), value, func() error {
		if !h.Auth.StillEdits(r, id) {
			return errNotStillEditing
		}
		return nil
	})
	var refused *secretfiles.Error
	switch {
	case err == nil:
		note()
		text := "Saved " + secret + " on " + where + ". Plan will show which services are recreated."
		// Said without showing it: either breaks most passwords.
		switch value[len(value)-1] {
		case '\n':
			text += " It ends in a newline."
		case ' ':
			text += " It ends in a space."
		}
		h.answerTyped(w, r, id, http.StatusOK, "success", text)
	case errors.Is(err, errNotStillEditing):
		// Not the panel: it is not theirs to read any more.
		audit.Failed(w)
		http.Error(w, notStillEditing, http.StatusForbidden)
	case errors.Is(err, secretfiles.ErrUnknown):
		note()
		audit.NoteOption(r.Context(), "outcome unknown")
		h.answerTyped(w, r, id, http.StatusBadGateway, "warn", "Not known whether "+secret+" was written on "+where+". Set it again.")
	case errors.Is(err, secretfiles.ErrUnrecorded):
		note()
		h.answerTyped(w, r, id, http.StatusBadGateway, "warn", "Written, but Brine could not record it. Set it again.")
	case errors.Is(err, secretfiles.ErrExternal):
		note()
		h.answerTyped(w, r, id, http.StatusConflict, "error", "A file Brine did not write is at that path on "+where+". It was not changed.")
	case errors.Is(err, secretfiles.ErrRevision):
		h.answerTyped(w, r, id, http.StatusConflict, "error", "Secrets changed elsewhere. Nothing was written; try again.")
	case errors.Is(err, secretfiles.ErrBusy):
		h.answerTyped(w, r, id, http.StatusConflict, "error", "The stack is busy. Nothing was written.")
	case errors.Is(err, secretfiles.ErrInvalid):
		h.answerTyped(w, r, id, http.StatusConflict, "error", "The host refused the request. Nothing was written.")
	case errors.As(err, &refused):
		h.answerTyped(w, r, id, http.StatusConflict, "error", "Nothing was written: "+refused.Reason+".")
	default:
		h.answerTyped(w, r, id, http.StatusConflict, "error", "Nothing was written. "+h.hostMessage(r.Context(), err).Text)
	}
}

// answerTyped answers with the panel as it now is, its field empty.
func (h *secretPages) answerTyped(w http.ResponseWriter, r *http.Request, id store.StackID, status int, tone, notice string) {
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, notice, status)
		return
	}
	d := h.secretsPanel(r, stack, func() {})
	d.Notice, d.Tone = notice, tone
	// Tells the page that this is the panel, to be shown whatever the status.
	w.Header().Set("X-Brine-Panel", "secrets")
	// The page reads again which secrets have no value.
	w.Header().Set("HX-Trigger", "brine:stack-changed")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	h.render(w, "managed-secrets", d)
}
