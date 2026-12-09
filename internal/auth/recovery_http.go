package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

type recoverySender interface {
	Send(context.Context, string, string) error
}

// EnableRecovery is a startup-only opt-in, never a live settings change.
func (a *Authenticator) EnableRecovery(sender recoverySender) error {
	if sender == nil || !a.Enabled() || a.CredentialFields() != (ManagedFields{true, true, true}) {
		return ErrCredentialManaged
	}
	a.recovery = sender
	a.mailSlots = make(chan struct{}, 2)
	return nil
}
func (a *Authenticator) RecoveryEnabled() bool { return a != nil && a.recovery != nil }

const recoverForm = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Recover member password</title></head><body><main><h1>Recover member password</h1><form method="post"><input type="hidden" name="action" value="request"><label>Member username <input name="login" autocomplete="username" required></label><button>Request recovery code</button></form><form method="post"><input type="hidden" name="action" value="redeem"><label>Member username <input name="login" autocomplete="username" required></label><label>Recovery code <input name="code" type="password" required></label><label>New password <input name="password" type="password" minlength="15" autocomplete="new-password" required></label><button>Reset password</button></form><a href="/login">Sign in</a></main></body></html>`

func recoveryForm(w http.ResponseWriter, r *http.Request) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/x-www-form-urlencoded" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		return false
	}
	for _, v := range r.PostForm {
		if len(v) != 1 {
			return false
		}
	}
	return true
}
func (a *Authenticator) HandleRecovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !a.RecoveryEnabled() || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	if r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, recoverForm)
		return
	}
	if r.Method != "POST" || !recoveryForm(w, r) {
		http.Error(w, "invalid request", 400)
		return
	}
	f := r.PostForm
	login := f.Get("login")
	if !memberName.MatchString(login) {
		http.Error(w, "invalid member name", 400)
		return
	}
	if !a.allowAttempt(clientIP(r)) {
		http.Error(w, "try later", 429)
		return
	}
	switch f.Get("action") {
	case "request":
		if len(f) != 2 {
			http.Error(w, "invalid request", 400)
			return
		}
		select {
		case a.mailSlots <- struct{}{}:
			go func() {
				defer func() { <-a.mailSlots }()
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				_ = a.sendReset(ctx, login, a.recovery)
			}()
		default:
			// Refuse before looking up the login: saturation must not reveal account state.
			w.Header().Set("Retry-After", "12")
			http.Error(w, "try later", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><title>Check your mailbox</title><main><p>If the member has a verified mailbox, check it for a current code.</p><a href="/recover-member">Enter recovery code</a></main></html>`)
	case "redeem":
		if len(f) != 4 {
			http.Error(w, "invalid request", 400)
			return
		}
		select {
		case a.derivations <- struct{}{}:
			defer func() { <-a.derivations }()
		default:
			http.Error(w, "try later", 503)
			return
		}
		if e := a.resetMember(login, f.Get("code"), f.Get("password")); e != nil {
			if errors.Is(e, errCredentialDurability) {
				http.Error(w, "Password change unconfirmed. Try ordinary sign-in before requesting another code.", 503)
				return
			}
			http.Error(w, "reset not completed", 403)
			return
		}
		http.Redirect(w, r, "/login", 303)
	default:
		http.Error(w, "invalid request", 400)
	}
}

func (a *Authenticator) enrollMailbox(w http.ResponseWriter, r *http.Request, sess *session, snapshot memberRecord) {
	if !recoveryForm(w, r) || !a.allowAttempt(clientIP(r)) {
		http.Error(w, "mailbox request not admitted", 403)
		return
	}
	f := r.PostForm
	action := f.Get("action")
	address := f.Get("address")
	cookie, e := r.Cookie(SessionCookie)
	if e != nil {
		http.Error(w, "session unavailable", 403)
		return
	}
	if action == "enroll" && len(f) == 4 {
		select {
		case a.derivations <- struct{}{}:
		default:
			http.Error(w, "try later", 503)
			return
		}
		login := loginCredential{user: snapshot.Login, salt: snapshot.Salt, passKey: snapshot.Verifier}
		matched := login.verify(snapshot.Login, f.Get("password"))
		<-a.derivations
		if !matched {
			http.Error(w, "mailbox request not admitted", 403)
			return
		}
		select {
		case a.mailSlots <- struct{}{}:
			defer func() { <-a.mailSlots }()
		default:
			http.Error(w, "mail unavailable", 503)
			return
		}
	} else if action != "confirm" || len(f) != 3 {
		http.Error(w, "invalid request", 400)
		return
	}
	var code string
	e = func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.sessions[cookie.Value] != sess || !a.now().Before(sess.expires) || r.Context().Err() != nil {
			return errMemberDenied
		}
		s, d, e := a.openMembersLocked()
		if e != nil {
			return e
		}
		defer s.close()
		for i := range d.Members {
			m := &d.Members[i]
			if m.ID != sess.memberID || sha256.Sum256(m.Salt) != sess.memberEpoch {
				continue
			}
			if action == "confirm" {
				e = m.confirmMailbox(f.Get("code"), a.now())
			} else {
				code, e = m.issueChallenge(address, "enroll", a.now())
			}
			if e != nil {
				return e
			}
			e = d.save(s)
			if errors.Is(e, errCredentialDurability) {
				a.management.uncertain = true
			}
			return e
		}
		return errMemberDenied
	}()
	if e != nil {
		http.Error(w, "mailbox change not confirmed", 403)
		return
	}
	if action == "enroll" && a.recovery.Send(r.Context(), address, code) != nil {
		http.Error(w, "Delivery unconfirmed. Check your mailbox; request a fresh code after expiration if needed.", 503)
		return
	}
	http.Redirect(w, r, "/", 303)
}
