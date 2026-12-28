package auth

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
)

const (
	factorSignInPath = "/login/factor"
	factorsPath      = "/settings/second-factor"

	// pendingCookie names a sign-in whose password was right and whose second
	// factor is asked for. It opens nothing but factorSignInPath.
	pendingCookie = "brine_factor"
	pendingLife   = 5 * time.Minute
	pendingTries  = 5
	maxPending    = 1000
)

type pendingSignIn struct {
	login     loginCredential
	next      string
	challenge []byte
	tries     int
	expires   time.Time
}

func (a *Authenticator) pendingCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: pendingCookie, Value: value, Path: factorSignInPath, HttpOnly: true, Secure: a.secureCookies(), SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

// signInLocal gives a verified password its session or, where there is a second
// factor, a pending sign-in that waits for it.
func (a *Authenticator) signInLocal(login loginCredential, next string) (id string, pending bool, err error) {
	id, sess, err := a.mintSession(login.user, RoleOwner)
	if err != nil {
		return "", false, err
	}
	asked, err := randomBytes(32)
	if err != nil {
		return "", false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.factors == nil || len(a.factors.Factors) == 0 {
		return id, false, a.admitLocked(id, sess, login)
	}
	sess.end()
	now := a.now()
	var oldest [sha256.Size]byte
	for key, one := range a.pending {
		if !now.Before(one.expires) {
			delete(a.pending, key)
		} else if was := a.pending[oldest]; was == nil || one.expires.Before(was.expires) {
			oldest = key
		}
	}
	if len(a.pending) >= maxPending {
		delete(a.pending, oldest)
	}
	a.pending[sha256.Sum256([]byte(id))] = &pendingSignIn{login: login, next: next, challenge: asked, expires: now.Add(pendingLife)}
	return id, true, nil
}

// pendingLocked is the live pending sign-in r's cookie names, or nil. Callers
// must hold a.mu.
func (a *Authenticator) pendingLocked(r *http.Request) (key [sha256.Size]byte, found *pendingSignIn) {
	cookie, err := r.Cookie(pendingCookie)
	if err != nil {
		return key, nil
	}
	key = sha256.Sum256([]byte(cookie.Value))
	if found = a.pending[key]; found != nil && !a.now().Before(found.expires) {
		delete(a.pending, key)
		return key, nil
	}
	return key, found
}

// HandleSignInFactor asks for the second factor after the password (GET) and
// checks it (POST).
func (a *Authenticator) HandleSignInFactor(w http.ResponseWriter, r *http.Request) {
	if a == nil || a.noAuth {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			http.Error(w, "cross-site login rejected", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
	}
	a.mu.Lock()
	_, waiting := a.pendingLocked(r)
	a.mu.Unlock()
	switch {
	case waiting == nil:
		http.SetCookie(w, a.pendingCookie("", -1))
		http.Redirect(w, r, "/login?again", http.StatusSeeOther)
	case r.Method == http.MethodPost:
		a.checkSignInFactor(w, r, waiting.login.user)
	default:
		a.renderSignInFactor(w, waiting, "", http.StatusOK)
	}
}

func (a *Authenticator) checkSignInFactor(w http.ResponseWriter, r *http.Request, user string) {
	noteIdentity(r.Context(), "login", user)
	if !a.allow(&a.factorTries, "address "+clientNetwork(r)) {
		noteRefusal(r.Context())
		noteReason(r.Context(), "too many tries from this address")
		a.renderLogin(w, r, tooManySignIns, http.StatusTooManyRequests)
		return
	}
	var passkey *Assertion
	if text := r.PostFormValue("passkey"); text != "" {
		if json.Unmarshal([]byte(text), &passkey) != nil || passkey == nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
	}
	id, sess, err := a.mintSession(user, RoleOwner)
	if err != nil {
		http.Error(w, "could not create session", http.StatusInternalServerError)
		return
	}
	a.mu.Lock()
	key, waiting := a.pendingLocked(r)
	if waiting == nil {
		a.mu.Unlock()
		sess.end()
		http.Redirect(w, r, "/login?again", http.StatusSeeOther)
		return
	}
	waiting.tries++
	how, err := a.useFactorLocked(r, waiting.challenge, r.PostFormValue("code"), passkey)
	if err == nil {
		err = a.admitLocked(id, sess, waiting.login)
	} else {
		sess.end()
	}
	ended := err == nil || errors.Is(err, errLoginChanged) || waiting.tries >= pendingTries
	if ended {
		delete(a.pending, key)
	}
	a.mu.Unlock()

	if ended {
		http.SetCookie(w, a.pendingCookie("", -1))
	}
	if err == nil {
		noteReason(r.Context(), how)
		http.SetCookie(w, a.sessionCookie(id))
		http.Redirect(w, r, waiting.next, http.StatusSeeOther)
		return
	}
	status, message := http.StatusUnauthorized, "That did not match. A one-time code works once: wait for the next one."
	switch {
	case errors.Is(err, ErrFactorsUnavailable):
		noteReason(r.Context(), how+" not checked: factors.json cannot be used")
		status, message = http.StatusServiceUnavailable, "Brine could not check or save that, so you are not signed in. Its log says more."
	case errors.Is(err, ErrFactorRate):
		noteReason(r.Context(), "too many wrong one-time codes")
		status, message = http.StatusTooManyRequests, "Too many wrong one-time codes. Use a passkey or a recovery code, or try again in an hour."
	case errors.Is(err, errLoginChanged):
		noteReason(r.Context(), "the sign-in was changed meanwhile")
	default:
		noteReason(r.Context(), "wrong "+how)
		if a.delay > 0 {
			time.Sleep(a.delay)
		}
	}
	if ended {
		r.PostForm.Set("next", waiting.next)
		a.renderLogin(w, r, "That did not work. Sign in again.", status)
		return
	}
	a.renderSignInFactor(w, waiting, message, status)
}

func (a *Authenticator) renderSignInFactor(w http.ResponseWriter, waiting *pendingSignIn, message string, status int) {
	data := struct {
		Error     string
		Codes     bool
		Challenge []byte
		Passkeys  []PasskeyRef
	}{Error: message, Challenge: waiting.challenge}
	a.mu.Lock()
	data.Passkeys = a.factors.passkeys()
	data.Codes = len(data.Passkeys) < len(a.factors.Factors)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = factorSignInTemplate.Execute(w, data)
}

// addsFactor reports a request that a login without the second factor it must
// have may still send: the page that adds one, and signing out.
func addsFactor(r *http.Request) bool {
	if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path {
		return false
	}
	return r.URL.Path == factorsPath || (r.Method == http.MethodPost && r.URL.Path == "/logout")
}

func sendToAddFactor(w http.ResponseWriter, r *http.Request) {
	mode := r.Header.Get("Sec-Fetch-Mode")
	switch {
	case r.Header.Get("HX-Request") == "true":
		w.Header().Set("HX-Redirect", factorsPath)
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodGet && !wantsJSON(r) && (mode == "" || mode == "navigate"):
		http.Redirect(w, r, factorsPath, http.StatusSeeOther)
	default:
		writeJSONError(w, http.StatusForbidden, "add a second factor first")
	}
}

// HandleFactors is the page that adds a second factor (GET), and every change to
// them (POST), from here and from Settings.
func (a *Authenticator) HandleFactors(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		a.changeFactors(w, r)
		return
	}
	sess, ok := a.cookieSession(r)
	if !ok || sess.person != "" || sess.role != RoleOwner {
		http.Redirect(w, r, "/settings/general", http.StatusSeeOther)
		return
	}
	state := a.Factors()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = addFactorTemplate.Execute(w, struct {
		FactorState
		CSRF, Host string
		Must       bool
	}{state, sess.csrf, a.passkeyHost(r), a.mustAddFactor(sess)})
}

func (a *Authenticator) changeFactors(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, message string) { writeJSONError(w, status, message) }
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		fail(http.StatusUnsupportedMediaType, "Expected JSON.")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var change FactorChange
	if decoder.Decode(&change) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(http.StatusBadRequest, "Invalid change.")
		return
	}
	result, what, err := a.ManageFactors(r, change)
	if err != nil {
		noteReason(r.Context(), "refused: "+what)
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrCredentialSession), errors.Is(err, ErrCredentialPassword), errors.Is(err, ErrFactorWrong):
			status = http.StatusForbidden
		case errors.Is(err, ErrCredentialRate), errors.Is(err, ErrFactorRate), errors.Is(err, ErrCredentialBusy):
			status = http.StatusTooManyRequests
		case errors.Is(err, ErrFactorAgain), errors.Is(err, ErrFactorNeeded), errors.Is(err, ErrFactorNotFound), errors.Is(err, ErrFactorLimit):
			status = http.StatusConflict
		case errors.Is(err, ErrFactorsUnavailable):
			status = http.StatusServiceUnavailable
		}
		text := []rune(err.Error())
		text[0] = unicode.ToUpper(text[0])
		fail(status, string(text)+".")
		return
	}
	if change.Action == AskPasskey {
		noteNothing(r.Context())
	} else {
		noteReason(r.Context(), what)
	}
	if result.SignedOut {
		a.ClearSessionCookie(w)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

const factorAlert = `<div class="ui-alert ui-alert-wrong" role="alert"{{if not .Error}} hidden{{end}} data-factor-error><span class="ui-mark ui-mark-wrong" role="img" aria-label="Wrong"></span><p class="ui-alert-text">{{.Error}}</p></div>`

var factorTemplates = template.New("").Funcs(template.FuncMap{"json": func(v any) (string, error) {
	text, err := json.Marshal(v)
	return string(text), err
}}).Funcs(staticFuncs)

var factorSignInTemplate = template.Must(template.Must(factorTemplates.Clone()).Parse(signInPage("Sign in", `    <h1>One more step.</h1>
    <p class="login-intro">Confirm that it is you with your second factor.</p>
    `+factorAlert+`
    {{if .Passkeys}}<form method="post" action="/login/factor" id="factor-passkey" data-challenge="{{json .Challenge}}" data-passkeys="{{json .Passkeys}}" hidden>
    <input type="hidden" name="passkey">
    <button type="submit">Use a passkey</button>
    </form>
    <p class="login-intro" id="factor-elsewhere" hidden></p>
    <noscript><p class="login-intro">A passkey needs JavaScript.</p></noscript>{{end}}
    {{if .Codes}}{{if .Passkeys}}<p class="login-or">Or with a one-time code</p>{{end}}
    <form method="post" action="/login/factor">
    <label for="code">One-time code</label>
    <input id="code" name="code" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]*" maxlength="8" required autofocus>
    <button type="submit">Sign in</button>
    </form>{{end}}
    <details class="login-more"><summary>Use a recovery code</summary>
    <form method="post" action="/login/factor">
    <label for="recovery">Recovery code</label>
    <input id="recovery" name="code" autocomplete="off" autocapitalize="none" spellcheck="false" required>
    <button type="submit">Sign in</button>
    </form></details>
    <p class="login-hint">Lost them all? Stop Brine and run <span class="mono">brine --reset-second-factor</span> <span class="mono">--data-dir &lt;dir&gt;</span> on its machine.</p>
    <p class="login-hint"><a href="/login">Start again</a></p>
<script src="{{static "second-factor.js"}}" defer></script>
`)))

var addFactorTemplate = template.Must(template.Must(factorTemplates.Clone()).Parse(signInPage("Add a second factor", `    <h1>Add a second factor</h1>
    {{if or (not .Kept) .Unreadable}}<p class="login-intro">{{if .Unreadable}}factors.json cannot be read, so nothing can be added.{{else}}Brine's data folder cannot hold secrets, so nothing can be added.{{end}} Brine's log says what to do.</p>
    {{else}}<p class="login-intro">{{if .Must}}The local login must have one. Nothing else opens until you add it.{{else}}Brine asks for it after the password.{{end}}</p>
    <noscript><p class="login-intro">This page needs JavaScript.</p></noscript>
    <div class="ui-alert ui-alert-wrong" role="alert" hidden data-factor-error><span class="ui-mark ui-mark-wrong" role="img" aria-label="Wrong"></span><p class="ui-alert-text"></p></div>
    <form id="factor-begin" data-factor-csrf="{{.CSRF}}" data-host="{{.Host}}">
    <fieldset class="login-choice"><legend>Kind</legend>
    <label><input type="radio" name="kind" value="add_codes" checked> One-time codes, from an app on your phone</label>
    <label><input type="radio" name="kind" value="add_passkey"> Passkey</label>
    </fieldset>
    <p class="login-note" id="factor-passkey-note">{{if .Host}}A passkey works only at <b>{{.Host}}</b>, and not at another address of this Brine.{{end}}</p>
    {{if .Factors}}<button type="button" class="login-quiet" data-factor-use hidden>Confirm with a passkey</button>
    <label for="confirm">One-time or recovery code you have now</label>
    <input id="confirm" name="code" autocomplete="one-time-code" autocapitalize="none" spellcheck="false" required>
    {{else}}<label for="confirm">Current password</label>
    <input id="confirm" name="password" type="password" autocomplete="current-password" required autofocus>{{end}}
    <button type="submit">Continue</button>
    </form>
    <form id="factor-prove" hidden>
    <div id="factor-codes-setup" hidden>
    <p class="login-note">Scan this with your app, or type the key in.</p>
    <img class="factor-qr" alt="QR code of the key below">
    <p class="factor-key"><code></code></p>
    </div>
    <label for="factor-name">Name</label>
    <input id="factor-name" name="name" maxlength="64" autocomplete="off">
    <div id="factor-code-field" hidden><label for="factor-code">Code the app shows now</label>
    <input id="factor-code" name="code" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]*" maxlength="8"></div>
    <p class="login-note" id="factor-passkey-step" role="status" hidden></p>
    <button type="submit">Add</button>
    </form>
    <section id="factor-recovery" hidden aria-labelledby="factor-recovery-title">
    <h2 id="factor-recovery-title" tabindex="-1">Save your recovery codes</h2>
    <p class="login-note">Each lets you in once without the factor. They are not shown again.</p>
    <ol class="factor-codes"></ol>
    <button type="button" class="login-quiet" data-factor-copy>Copy</button>
    <p class="login-note" role="status" data-factor-copied></p>
    <a class="login-sso" href="{{if .Must}}/{{else}}/settings/general{{end}}">I have saved them</a>
    </section>{{end}}
    {{if .Must}}<form method="post" action="/logout"><input type="hidden" name="_csrf" value="{{.CSRF}}"><button class="login-quiet" type="submit">Sign out</button></form>
    {{else}}<p class="login-hint" id="factor-cancel"><a href="/settings/general">Back to Settings</a></p>{{end}}
<script src="{{static "second-factor.js"}}" defer></script>
`)))
