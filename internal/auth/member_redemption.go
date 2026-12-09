package auth

import (
	"mime"
	"net/http"
	"strings"
)

const redemptionForm = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Accept invitation — Brine</title></head><body><main><h1>Accept invitation</h1><form method="post" action="/accept-invitation"><label>Invited username <input name="login" required autocomplete="username"></label><label>Invitation code <input name="code" type="password" required autocomplete="off"></label><label>New password <input name="password" type="password" minlength="15" required autocomplete="new-password"></label><button>Accept invitation</button></form></main></body></html>`

// HandleMemberInvite never accepts a token in a URL and never creates a login
// session. The holder supplies the privately delivered, time-limited capability.
func (a *Authenticator) HandleMemberInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !a.Enabled() || r.URL.RawQuery != "" || a.CredentialFields() != (ManagedFields{true, true, true}) {
		http.NotFound(w, r)
		return
	}
	if r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(redemptionForm))
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != "POST" || media != "application/x-www-form-urlencoded" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		http.Error(w, "invalid invitation request", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || len(r.PostForm) != 3 || len(r.PostForm["login"]) != 1 || len(r.PostForm["code"]) != 1 || len(r.PostForm["password"]) != 1 {
		http.Error(w, "invalid invitation request", 400)
		return
	}
	select {
	case a.derivations <- struct{}{}:
		defer func() { <-a.derivations }()
	default:
		http.Error(w, "temporarily busy", 503)
		return
	}
	if !a.allowAttempt(clientIP(r)) {
		http.Error(w, "try later", 429)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, d, e := a.openMembersLocked()
	if e != nil {
		http.Error(w, "member state unavailable", 503)
		return
	}
	defer s.close()
	login := r.PostForm.Get("login")
	if strings.EqualFold(login, a.login.user) || d.accept(login, r.PostForm.Get("code"), r.PostForm.Get("password"), a.now()) != nil {
		http.Error(w, "invitation not accepted", 403)
		return
	}
	if e := d.save(s); e != nil {
		http.Error(w, "could not confirm outcome; check sign-in before retrying", 503)
		return
	}
	http.Redirect(w, r, "/login", 303)
}
