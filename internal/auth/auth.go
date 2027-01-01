// Package auth provides Brine's authentication and roles: a login form with
// server-side sessions, CSRF protection for cookie-authenticated requests, the
// owner's API token, personal tokens with a role and an end date, tokens limited
// to stacks, and a read-only key for metrics.
package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth/rounds"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

const (
	// SessionCookie is the name of the session cookie.
	SessionCookie = "brine_session"
	csrfHeader    = "X-CSRF-Token"
	csrfField     = "_csrf"

	passwordKeyLength = 32
)

// Config configures an Authenticator.
type Config struct {
	User          string
	Password      string
	APIToken      string
	NoAuth        bool
	SecureCookies bool
	SessionTTL    time.Duration
}

// Authenticator validates credentials and guards HTTP handlers.
type Authenticator struct {
	// mu protects the live login, token, key, file digest, and sessions.
	login       loginCredential
	tokenHash   []byte
	metricsHash []byte // nil: no metrics key
	management  *credentialManagement
	people      *people                                                   // nil: no personal tokens
	limited     *limitedTokens                                            // nil: no limited tokens
	tokenDays   int                                                       // of the settings file, or 0
	stackNamed  func(host, name string) (store.StackID, time.Time, error) // see SetStacks
	groups      func() (map[string]Group, error)                          // see SetGroups
	stackFiles  func(id store.StackID) (time.Time, bool, error)           // see SetStackFiles
	granted     map[string]map[grant]bool                                 // by group ID, see GroupsChanged
	factors     *factors                                                  // nil: no second factors
	oidc        *provider                                                 // nil: no sign-in through a provider
	public      *url.URL                                                  // --public-url; nil: not told
	routes      chi.Routes                                                // see SetRoutes
	pages       func(http.Handler) http.Handler                           // see SetPages
	gitOn       func() bool                                               // see SetGit

	noAuth bool
	secure bool
	unused atomic.Bool // the password was made by this process, and nobody has signed in with it
	ttl    time.Duration

	delay time.Duration // failed-login delay (tests set this to 0)
	now   func() time.Time

	mu       sync.Mutex
	sessions map[string]*session
	// ended are sessions that an access change ended: see noteEnded.
	ended     map[string]endedSession
	attemptMu sync.Mutex // independent of session operations
	attemptTable
	starts      attemptTable
	factorTries attemptTable
	gitTries    attemptTable
	// pending are the sign-ins between the password and the second factor, by
	// the hash of their cookie. mu guards it.
	pending     map[[sha256.Size]byte]*pendingSignIn
	derivations chan struct{} // bounds concurrent password checks across all clients
}

type session struct {
	// submission serializes logout with the start and completion of an authorized transfer.
	submission chan struct{}
	// life ends when the session is signed out, expired or revoked. What the
	// session has open ends with it.
	life    context.Context
	end     context.CancelFunc
	user    string
	role    Role
	csrf    string
	expires time.Time
	// person is the handle of who signed in through the provider, and authed
	// when the provider says they last proved who they are (auth_time; zero
	// when it does not say); empty for the local owner.
	person string
	authed time.Time
	// lined is set for a person who has lines and no role, and held for one of
	// those without a line for all stacks. role is that line's, or viewer, and
	// each request says what their lines give; see raise and admitHeld.
	lined, held bool
	// adding is a second factor begun here, and challenge what a passkey was
	// last asked to sign here. Authenticator.mu guards both.
	adding    *addingFactor
	challenge challenge
}

// endedSession is one that a change of a person's access ended, kept until it
// would have expired so that what it sends next is recorded under their name. It
// lets nobody in.
type endedSession struct {
	user    string
	role    Role
	expires time.Time
}

// noteEnded names whose session r was, where an access change ended it and r
// asks for a change. r is refused all the same.
func (a *Authenticator) noteEnded(r *http.Request) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || !requiresCSRF(r.Method) {
		return
	}
	a.mu.Lock()
	ended, ok := a.ended[c.Value]
	ok = ok && a.now().Before(ended.expires)
	a.mu.Unlock()
	if ok {
		noteIdentity(r.Context(), "cookie", ended.user)
		noteRole(r.Context(), ended.role)
		noteRefusal(r.Context())
	}
}

type ctxKey struct{}

type requestInfo struct {
	method string // "cookie", "bearer", "key" or "none"
	user   string
	csrf   string
	role   Role // 0 for the metrics key
	person string
	// holder is the person a personal token belongs to; "" is the local owner.
	holder string
	// proposer is set for a token that only proposes changes.
	proposer *Proposer
	// limit is set for a limited token.
	limit *Limit
	// token is the ID of a personal or limited token, and ownerKey is set for
	// the owner's API token instead.
	token    string
	ownerKey bool
	// held is what a held person's lines cover, and heldStack the stack of the
	// address, which they were admitted for.
	held      *access
	heldStack *BoundStack
	// raised is what the lines of a person with one for all stacks cover, and
	// most the highest role the credential may have on a stack.
	raised *access
	most   Role
	// edits is set on a stack's route for a browser whose person has Edit on
	// that stack, and byEdit when only that admitted the request, to a route of
	// the stack's files when editFiles.
	edits, byEdit, editFiles bool
}

// New creates an Authenticator. In NoAuth mode all requests are allowed and
// CSRF checks are disabled; use it only for local development.
func New(cfg Config) (*Authenticator, error) {
	a := newAuthenticator(cfg)
	if cfg.NoAuth {
		return a, nil
	}
	if strings.TrimSpace(cfg.User) == "" {
		return nil, fmt.Errorf("auth user is required")
	}
	if cfg.Password == "" {
		return nil, fmt.Errorf("auth password is required")
	}
	password, err := hashPassword(cfg.Password)
	if err != nil {
		return nil, err
	}
	a.login = loginCredential{user: cfg.User, passwordHash: password}
	if cfg.APIToken != "" {
		a.tokenHash = hashToken(cfg.APIToken)
	}
	return a, nil
}

func newAuthenticator(cfg Config) *Authenticator {
	a := &Authenticator{
		noAuth:       cfg.NoAuth,
		secure:       cfg.SecureCookies,
		ttl:          cfg.SessionTTL,
		delay:        250 * time.Millisecond,
		now:          time.Now,
		sessions:     make(map[string]*session),
		ended:        make(map[string]endedSession),
		pending:      make(map[[sha256.Size]byte]*pendingSignIn),
		attemptTable: attemptTable{attempts: make(map[string]*attempt)},
		derivations:  make(chan struct{}, maxConcurrentDerivations),
	}
	if a.ttl <= 0 {
		a.ttl = 12 * time.Hour
	}
	return a
}

// Enabled reports whether authentication is active.
func (a *Authenticator) Enabled() bool { return a != nil && !a.noAuth }

// Middleware rejects unauthenticated requests, enforces CSRF for cookie
// sessions, and stores the authenticated identity in the request context.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gitAddress(r) {
			a.serveGit(w, r, next)
			return
		}
		if a.asksDiff(r) {
			a.serveDiff(w, r, next)
			return
		}
		if a == nil || a.noAuth {
			next := a.inPages(next)
			if !localDevRequest(r) {
				http.Error(w, "no-auth requests require a local host and same origin", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r.WithContext(withInfo(r.Context(), requestInfo{method: "none", user: "dev", role: RoleOwner})))
			return
		}
		if r.URL.RawPath == "" && path.Clean(r.URL.Path) == r.URL.Path && (isPublicPath(r.URL.Path) || a.isProviderPath(r.URL.Path)) {
			next.ServeHTTP(w, r)
			return
		}

		if token := bearerToken(r); token != "" {
			a.serveToken(w, r, next, token)
			return
		}

		sess := a.sessionFromRequest(r)
		if sess != nil {
			if requiresCSRF(r.Method) && !a.checkCSRF(r, sess) {
				noteIdentity(r.Context(), "cookie", sess.user)
				noteRole(r.Context(), sess.role)
				writeJSONError(w, http.StatusForbidden, "invalid or missing CSRF token")
				return
			}
			info := requestInfo{method: "cookie", user: sess.user, csrf: sess.csrf, role: sess.role, person: sess.person}
			route, _ := a.route(r)
			refused := 0
			if sess.lined {
				info = a.lined(info, a.linesOf(sess.person), RoleDeployer)
			}
			if info.held != nil {
				info, refused = a.admitHeld(r, info, RoleDeployer)
			} else if info = a.raise(r, info); !a.permits(r, info.role) && !(sess.person != "" && personRoutes[route]) && !a.admitEdit(&info, route) {
				refused = http.StatusForbidden
			}
			if refused != 0 {
				a.inPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					refuseHeld(w, r, info, refused)
				})).ServeHTTP(w, r.WithContext(withInfo(r.Context(), info)))
				return
			}
			if a.mustAddFactor(sess) && !addsFactor(r) {
				noteIdentity(r.Context(), "cookie", sess.user)
				noteRole(r.Context(), sess.role)
				sendToAddFactor(w, r)
				return
			}
			// Kept nowhere, so that Back after sign-out asks again instead
			// of redrawing what was on the screen.
			w.Header().Set("Cache-Control", "no-store")
			ctx := withInfo(r.Context(), info)
			// A stream ends with its session. A change that was admitted
			// finishes.
			if !requiresCSRF(r.Method) {
				live, cancel := context.WithDeadline(ctx, sess.expires)
				defer cancel()
				defer context.AfterFunc(sess.life, cancel)()
				ctx = live
			}
			a.inPages(next).ServeHTTP(w, r.WithContext(ctx))
			return
		}

		a.noteEnded(r)
		signedOut(w, r)
	})
}

// SetPages is startup-only: what draws the plain errors a signed-in browser is
// answered with as pages. It runs around the check of the role. It is not given
// to New, as the pages are made with the Authenticator.
func (a *Authenticator) SetPages(pages func(http.Handler) http.Handler) { a.pages = pages }

func (a *Authenticator) inPages(next http.Handler) http.Handler {
	if a == nil || a.pages == nil {
		return next
	}
	return a.pages(next)
}

// serveToken serves a request that carries a bearer token: the owner's API
// token, a personal one or the metrics key.
func (a *Authenticator) serveToken(w http.ResponseWriter, r *http.Request, next http.Handler, secret string) {
	info, expires, revoked, ok := a.whoseToken(secret)
	if !ok {
		noteRefusal(r.Context())
		writeJSONError(w, http.StatusUnauthorized, "invalid API token")
		return
	}
	info, status, why := a.judgeToken(r, info)
	switch {
	case status == 0:
		serveBearer(w, r, next, info, expires, revoked)
	case why != "":
		noteIdentity(r.Context(), info.method, info.user)
		noteRole(r.Context(), info.role)
		noteRefusal(r.Context())
		writeJSONError(w, status, why)
	case info.held != nil:
		refuseHeld(w, r, info, status)
	default:
		refuseRole(w, r, info.method, info.user, info.role)
	}
}

// whoseToken is whose secret is, of every kind of token there is, before what
// it may do is judged. revoked is nil for a key that does not end.
func (a *Authenticator) whoseToken(secret string) (info requestInfo, expires time.Time, revoked context.Context, ok bool) {
	user, owner, metrics := a.tokenIdentity(secret)
	switch {
	case owner:
		return requestInfo{method: "bearer", user: user, role: RoleOwner, ownerKey: true}, expires, nil, true
	case metrics:
		return requestInfo{method: "key", user: metricsActor}, expires, nil, true
	}
	if info, expires, revoked, ok = a.limitedToken(secret); ok {
		return info, expires, revoked, true
	}
	actor, holder, role, proposer, lines, expires, revoked, ok := a.personalToken(secret)
	if !ok {
		return requestInfo{}, expires, nil, false
	}
	info = requestInfo{method: "bearer", user: actor, role: role, holder: holder, proposer: proposer, token: a.tokenID(secret)}
	if lines != nil {
		info = a.lined(info, lines, info.role)
	}
	return info, expires, revoked, true
}

// judgeToken is what the token behind info may do with r, by one rule for the
// API, the pages a token reaches and Git. status is 0 where it may, and info is
// then as the handler sees it. why is empty where the refusal is a role's or a
// held person's, which the caller words.
func (a *Authenticator) judgeToken(r *http.Request, info requestInfo) (requestInfo, int, string) {
	switch {
	// The metrics key reads that one page and nothing else.
	case info.method == "key":
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" || r.URL.RawPath != "" || r.URL.RawQuery != "" {
			return info, http.StatusForbidden, "the metrics key only reads /metrics"
		}
	case info.limit != nil:
		return a.permitsLimited(r, info)
	case info.held != nil:
		info, status := a.admitHeld(r, info, info.role)
		return info, status, ""
	default:
		if info = a.raise(r, info); !a.permits(r, info.role) && !(info.proposer != nil && a.permitsProposal(r, info.proposer)) {
			return info, http.StatusForbidden, ""
		}
	}
	return info, 0, ""
}

// serveBearer serves an admitted request of a token that ends at expires, or
// with revoked.
func serveBearer(w http.ResponseWriter, r *http.Request, next http.Handler, info requestInfo, expires time.Time, revoked context.Context) {
	ctx := withInfo(r.Context(), info)
	// A stream ends with its token. A change that was admitted finishes; what
	// Git sends by POST is only read.
	if revoked != nil && (!requiresCSRF(r.Method) || gitAddress(r)) {
		ctx2, cancel := context.WithDeadline(ctx, expires)
		defer cancel()
		defer context.AfterFunc(revoked, cancel)()
		ctx = ctx2
	}
	next.ServeHTTP(w, r.WithContext(ctx))
}

// refuseRole answers an account whose role does not reach the route.
func refuseRole(w http.ResponseWriter, r *http.Request, method, user string, role Role) {
	noteIdentity(r.Context(), method, user)
	noteRole(r.Context(), role)
	noteRefusal(r.Context())
	why := "your role does not allow this"
	if role == rolePropose {
		why = "this token only reads and proposes changes for its stacks"
	}
	if wantsJSON(r) {
		writeJSONError(w, http.StatusForbidden, why)
		return
	}
	http.Error(w, why, http.StatusForbidden)
}

// signInHeader marks the answer to a page's own fetch as a session that is
// gone, so that the page goes to sign-in.
const signInHeader = "Brine-Sign-In"

// signedOut answers a request without a session so that the person reaches
// sign-in and then the page they were on, whatever asked: a navigation, htmx, a
// form or a script's fetch. Nothing was changed.
func signedOut(w http.ResponseWriter, r *http.Request) {
	// A browser names its mode on HTTPS and on localhost only; elsewhere a
	// script's fetch follows the redirect and the page sees where it went.
	mode := r.Header.Get("Sec-Fetch-Mode")
	fetched := mode != "" && mode != "navigate"
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	// Only a browser that had a session, or that sends something, was signed
	// out; a first visit was not.
	_, cookieErr := r.Cookie(SessionCookie)
	login := func(page string) string {
		q := url.Values{}
		if next := safeNext(page); next != "/" {
			q.Set("next", next)
		}
		if cookieErr == nil || !read {
			q.Set("signedout", "1")
		}
		if len(q) == 0 {
			return "/login"
		}
		return "/login?" + q.Encode()
	}
	switch {
	case r.Header.Get("HX-Request") == "true":
		w.Header().Set("HX-Redirect", login(pageOf(r.Header.Get("HX-Current-URL"))))
		w.WriteHeader(http.StatusUnauthorized)
	case wantsJSON(r):
		w.Header().Set(signInHeader, "1")
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
	case read && !fetched:
		http.Redirect(w, r, login(r.URL.RequestURI()), http.StatusFound)
	case !fetched && isFormContentType(r) && strings.Contains(r.Header.Get("Accept"), "text/html"):
		http.Redirect(w, r, login(pageOf(r.Referer())), http.StatusSeeOther)
	default:
		w.Header().Set(signInHeader, "1")
		http.Error(w, "authentication required", http.StatusUnauthorized)
	}
}

// pageOf is the path, query and fragment of a page's address.
func pageOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	page := u.RequestURI()
	if u.Fragment != "" {
		page += "#" + u.EscapedFragment()
	}
	return page
}

// localDevRequest limits browser access in no-auth mode. Loopback binding alone
// does not prevent DNS rebinding or cross-origin requests from a victim browser.
// This is defense in depth, not a replacement for authentication or a proxy ACL.
func localDevRequest(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.Trim(host, "[]")
	}
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
	}
	return true
}

// Authenticated reports an authenticated session or bearer token, excluding no-auth mode.
func Authenticated(r *http.Request) bool {
	info, ok := r.Context().Value(ctxKey{}).(requestInfo)
	return ok && (info.method == "cookie" || info.method == "bearer" || info.method == "key")
}

// CookieAuthenticated reports whether middleware authenticated this request by cookie.
func CookieAuthenticated(r *http.Request) bool {
	info, ok := r.Context().Value(ctxKey{}).(requestInfo)
	return ok && info.method == "cookie" && info.csrf != ""
}

// Identity returns only the trusted authenticated account name, never credentials.
func Identity(r *http.Request) string {
	if !Authenticated(r) {
		return ""
	}
	info, _ := r.Context().Value(ctxKey{}).(requestInfo)
	return info.user
}

// CSRFFor returns the CSRF token for the current session, or "" when the
// request was authenticated with a bearer token or auth is disabled.
func (a *Authenticator) CSRFFor(r *http.Request) string {
	if info, ok := r.Context().Value(ctxKey{}).(requestInfo); ok {
		return info.csrf
	}
	return ""
}

// User returns the authenticated user for the request.
func (a *Authenticator) User(r *http.Request) string {
	if info, ok := r.Context().Value(ctxKey{}).(requestInfo); ok {
		return info.user
	}
	return ""
}

// HandleLogin serves the login form (GET) and processes logins (POST).
func (a *Authenticator) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if a == nil || a.noAuth {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if a.sessionFromRequest(r) != nil {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		a.renderLogin(w, r, "", http.StatusOK)
	case http.MethodPost:
		a.handleLoginPost(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Authenticator) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	if a.refuseOtherSite(w, r) {
		return
	}
	// Anyone can post here: a name, a password and where to go next.
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	// Said before the password is looked at, so that it tells nothing about it.
	if a.factorsBroken() {
		noteReason(r.Context(), "factors.json cannot be used")
		a.renderLogin(w, r, "The second factors cannot be read, so the password is not accepted. Brine's log says what to do.", http.StatusServiceUnavailable)
		return
	}
	// Reject overload instead of accumulating unbounded waiting requests. Acquire
	// before admission so a busy server does not consume a client's budget.
	select {
	case a.derivations <- struct{}{}:
	default:
		a.renderLogin(w, r, "Too many people sign in right now. Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	if !a.allowAttempt(clientNetwork(r)) {
		<-a.derivations
		a.renderLogin(w, r, tooManySignIns, http.StatusTooManyRequests)
		return
	}

	user := r.PostFormValue("user")
	password := r.PostFormValue("password")
	a.mu.Lock()
	login := a.login
	a.mu.Unlock()
	valid := func() bool {
		defer func() { <-a.derivations }()
		return login.verify(user, password)
	}()
	if !valid {
		if a.delay > 0 {
			time.Sleep(a.delay)
		}
		a.renderLogin(w, r, wrongPassword, http.StatusUnauthorized)
		return
	}
	a.unused.Store(false)

	// Only a verified sign-in is attributed; a failed one never records the submitted name.
	noteIdentity(r.Context(), "login", login.user)
	next := safeNext(r.PostFormValue("next"))
	id, pending, err := a.signInLocal(login, next)
	switch {
	case err == errLoginChanged:
		a.renderLogin(w, r, "Sign-in changed. Please try again.", http.StatusUnauthorized)
		return
	case err != nil:
		http.Error(w, "could not create session", http.StatusInternalServerError)
		return
	case pending:
		noteReason(r.Context(), "password only; second factor asked for")
		http.SetCookie(w, a.pendingCookie(id, int(pendingLife/time.Second)))
		http.Redirect(w, r, factorSignInPath, http.StatusSeeOther)
		return
	}
	http.SetCookie(w, a.sessionCookie(id))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Authenticator) sessionCookie(id string) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.secureCookies(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(a.ttl.Seconds()),
	}
}

// SubmissionLease revalidates the cookie session and serializes a submission
// with logout. The caller must release it promptly after the network operation.
// If logout wins first, acquisition fails. If submission wins, logout waits;
// a network request already started cannot be recalled. No session identifier
// is returned. A deadline prevents starting work after session expiry.
// SessionContext is a revocable lifetime for an authenticated cookie request.
// Unlike SubmissionLease it does not delay logout. Logout and expiration cancel
// the context; already written or buffered response bytes cannot be recalled.
func (a *Authenticator) SessionContext(r *http.Request) (context.Context, func(), bool) {
	if a == nil || !a.Enabled() {
		return nil, nil, false
	}
	info, ok := r.Context().Value(ctxKey{}).(requestInfo)
	if !ok || info.method != "cookie" || info.csrf == "" {
		return nil, nil, false
	}
	cookie, err := r.Cookie(SessionCookie)
	if err != nil || cookie.Value == "" {
		return nil, nil, false
	}
	a.mu.Lock()
	sess := a.sessions[cookie.Value]
	valid := sess != nil && a.now().Before(sess.expires) && subtle.ConstantTimeCompare([]byte(info.csrf), []byte(sess.csrf)) == 1 && r.Context().Err() == nil
	if !valid {
		a.mu.Unlock()
		return nil, nil, false
	}
	ctx, cancel := context.WithDeadline(r.Context(), sess.expires)
	stop := context.AfterFunc(sess.life, cancel)
	a.mu.Unlock()
	return ctx, func() { stop(); cancel() }, true
}

// SessionLife ends when the cookie session behind r does.
func (a *Authenticator) SessionLife(r *http.Request) context.Context {
	if a != nil {
		if sess := a.sessionFromRequest(r); sess != nil {
			return sess.life
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return ended
}

func (a *Authenticator) SubmissionLease(r *http.Request) (context.Context, func(), bool) {
	if a == nil || !a.Enabled() {
		return nil, nil, false
	}
	info, ok := r.Context().Value(ctxKey{}).(requestInfo)
	if !ok || info.method != "cookie" || info.csrf == "" {
		return nil, nil, false
	}
	cookie, err := r.Cookie(SessionCookie)
	if err != nil || cookie.Value == "" {
		return nil, nil, false
	}
	a.mu.Lock()
	sess := a.sessions[cookie.Value]
	a.mu.Unlock()
	if sess == nil {
		return nil, nil, false
	}
	select {
	case <-r.Context().Done():
		return nil, nil, false
	case sess.submission <- struct{}{}:
	}
	a.mu.Lock()
	valid := r.Context().Err() == nil && a.sessions[cookie.Value] == sess && a.now().Before(sess.expires) && subtle.ConstantTimeCompare([]byte(info.csrf), []byte(sess.csrf)) == 1
	a.mu.Unlock()
	if !valid {
		<-sess.submission
		return nil, nil, false
	}
	ctx, cancel := context.WithDeadline(r.Context(), sess.expires)
	return ctx, func() { cancel(); <-sess.submission }, true
}

// HandleLogout clears the session and redirects to the login page.
func (a *Authenticator) HandleLogout(w http.ResponseWriter, r *http.Request) {
	to, ended := "/login", false
	if a != nil {
		if c, err := r.Cookie(SessionCookie); err == nil {
			a.mu.Lock()
			sess := a.sessions[c.Value]
			a.mu.Unlock()
			if sess != nil {
				select {
				case <-r.Context().Done():
					http.Error(w, "Logout cancelled; session remains active", http.StatusRequestTimeout)
					return
				case sess.submission <- struct{}{}:
				}
				if r.Context().Err() != nil {
					<-sess.submission
					http.Error(w, "Logout cancelled; session remains active", http.StatusRequestTimeout)
					return
				}
				a.mu.Lock()
				if r.Context().Err() != nil {
					a.mu.Unlock()
					<-sess.submission
					http.Error(w, "Logout cancelled; session remains active", http.StatusRequestTimeout)
					return
				}
				if a.sessions[c.Value] == sess {
					a.endLocked(c.Value, sess)
					ended = true
				}
				if sess.person != "" {
					to = "/login?sso=out"
				}
				a.mu.Unlock()
				<-sess.submission
			}
		}
	}
	if !ended {
		noteNothing(r.Context())
	}
	a.ClearSessionCookie(w)
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ClearSessionCookie removes the browser's cookie after server-side revocation.
func (a *Authenticator) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookie,
		Path:     "/",
		HttpOnly: true,
		Secure:   a != nil && a.secureCookies(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

const wrongPassword = "Invalid username or password."

const tooManySignIns = "Too many sign-in attempts. Wait a few minutes, then try again."

// signInChanged is what sign-in says after Settings changed it. The address,
// changed=, only picks which.
var signInChanged = map[string]string{
	"password": "Your password was changed. Sign in again.",
	"username": "Your username was changed. Sign in again.",
	"both":     "Your username and password were changed. Sign in again.",
}

// renderLogin shows the sign-in page. It has the way to sign in and nothing else,
// but for what helps now: why it did not work, and where a password is found.
func (a *Authenticator) renderLogin(w http.ResponseWriter, r *http.Request, errMsg string, status int) {
	// A refused sign-in posts where it was going; keep it for the next try.
	next := r.URL.Query().Get("next")
	if next == "" && r.Method == http.MethodPost {
		next = r.PostFormValue("next")
	}
	data := struct {
		Error     string
		Next      string
		SignedOut bool
		SSO       string // where the provider button leads; "" for none
		Notice    string
		First     bool   // nobody has used the password that this process made
		Wrong     bool   // the password was not right
		Given     bool   // the password comes from how Brine is started
		User      string // the name as typed, kept after a wrong password
	}{
		Error:     errMsg,
		Next:      safeNext(next),
		SignedOut: r.URL.Query().Get("signedout") == "1",
		First:     a.unused.Load(),
		Wrong:     errMsg == wrongPassword,
		Given:     !a.CredentialFields().Password,
	}
	// Whatever the name, so that it tells nothing about which one exists.
	if data.Wrong {
		data.User = r.PostFormValue("user")
	}
	if a.oidc != nil {
		data.SSO = ssoStartPath
		if data.Next != "/" {
			data.SSO += "?" + url.Values{"next": {data.Next}}.Encode()
		}
		if errMsg == "" {
			data.Error, data.Notice = ssoMessage(r.URL.Query().Get("sso"))
		}
	}
	if notice := signInChanged[r.URL.Query().Get("changed")]; notice != "" {
		data.Notice = notice
	}
	if r.URL.Query().Has("again") {
		data.Notice = "That sign-in has ended. Sign in again."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Under no-referrer, which the provider's way back sets, a browser posts
	// this form with Origin "null", which refuseOtherSite refuses.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = loginTemplate.Execute(w, data)
}

// A snapshot's slices are read-only; password updates replace rather than
// modify them. The revision binds a verified login to session creation.
type loginCredential struct {
	user string
	passwordHash
	revision uint64
}

func (c loginCredential) verify(user, password string) bool {
	// Always derive the key so that a wrong username does not return faster.
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(c.user)) == 1
	candidate, err := pbkdf2.Key(sha256.New, password, c.Salt, rounds.Password, passwordKeyLength)
	passOK := err == nil && subtle.ConstantTimeCompare(candidate, c.Key) == 1
	return userOK && passOK
}

// metricsActor names the metrics key in the audit log.
const metricsActor = "metrics-key"

// tokenIdentity says whether a bearer token is the owner's API token or the
// metrics key, and the owner's name.
func (a *Authenticator) tokenIdentity(token string) (user string, owner, metrics bool) {
	got := hashToken(token)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.login.user, subtle.ConstantTimeCompare(got, a.tokenHash) == 1, subtle.ConstantTimeCompare(got, a.metricsHash) == 1
}

// StartSession gives a name that is not the password's owner a session with
// role. No route calls it: sign-in through a provider goes by person.
func (a *Authenticator) StartSession(user string, role Role) (string, error) {
	if user == "" || role.String() == "" {
		return "", errors.New("a session needs a user and a role")
	}
	a.mu.Lock()
	login := a.login
	a.mu.Unlock()
	login.user = user
	return a.newSession(login, role)
}

func (a *Authenticator) newSession(login loginCredential, role Role) (string, error) {
	id, sess, err := a.mintSession(login.user, role)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return id, a.admitLocked(id, sess, login)
}

// admitLocked lets a session in, unless the login it was verified against has
// changed since. Callers must hold a.mu.
func (a *Authenticator) admitLocked(id string, sess *session, login loginCredential) error {
	if a.login.revision != login.revision {
		sess.end()
		return errLoginChanged
	}
	a.pruneLocked()
	a.sessions[id] = sess
	return nil
}

// mintSession makes a session that is not admitted yet.
func (a *Authenticator) mintSession(user string, role Role) (string, *session, error) {
	idRaw := make([]byte, 32)
	if _, err := rand.Read(idRaw); err != nil {
		return "", nil, err
	}
	csrfRaw := make([]byte, 32)
	if _, err := rand.Read(csrfRaw); err != nil {
		return "", nil, err
	}
	id := base64.RawURLEncoding.EncodeToString(idRaw)
	sess := &session{
		submission: make(chan struct{}, 1),
		user:       user,
		role:       role,
		csrf:       base64.RawURLEncoding.EncodeToString(csrfRaw),
		expires:    a.now().Add(a.ttl),
	}
	sess.life, sess.end = context.WithCancel(context.Background())
	return id, sess, nil
}

// endLocked revokes a session. Callers must hold a.mu.
func (a *Authenticator) endLocked(id string, sess *session) {
	delete(a.sessions, id)
	sess.end()
}

func (a *Authenticator) sessionFromRequest(r *http.Request) *session {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sess := a.sessions[c.Value]
	if sess == nil {
		return nil
	}
	if !a.now().Before(sess.expires) {
		a.endLocked(c.Value, sess)
		return nil
	}
	return sess
}

// pruneLocked drops expired sessions. Callers must hold a.mu.
func (a *Authenticator) pruneLocked() {
	now := a.now()
	maps.DeleteFunc(a.ended, func(_ string, s endedSession) bool { return !now.Before(s.expires) })
	for id, sess := range a.sessions {
		if !now.Before(sess.expires) {
			a.endLocked(id, sess)
		}
	}
}

func (a *Authenticator) checkCSRF(r *http.Request, sess *session) bool {
	token := r.Header.Get(csrfHeader)
	if token == "" && isFormContentType(r) {
		_ = r.ParseForm()
		token = r.PostFormValue(csrfField)
	}
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(sess.csrf)) == 1
}

func isPublicPath(path string) bool {
	switch path {
	case "/login", factorSignInPath, "/api/health", "/favicon.ico", "/robots.txt":
		return true
	}
	return strings.HasPrefix(path, "/static/")
}

func requiresCSRF(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

func wantsJSON(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func isFormContentType(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	return strings.HasPrefix(ct, "application/x-www-form-urlencoded") ||
		strings.HasPrefix(ct, "multipart/form-data")
}

func safeNext(next string) string {
	// Browsers read a backslash as a slash and drop tabs and newlines, so
	// "/\host" and the like would leave this site.
	if next == "" || strings.ContainsFunc(next, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	return next
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientNetwork is what limits count a request for.
func clientNetwork(r *http.Request) string { return httpx.Network(clientIP(r)) }

func withInfo(ctx context.Context, info requestInfo) context.Context {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.set(info.method, info.user)
		noteRole(ctx, info.role)
		sink.admit()
	}
	return context.WithValue(ctx, ctxKey{}, info)
}

type sinkKey struct{}

// noteIdentity reports a session identity for a request that is about to be refused.
func noteIdentity(ctx context.Context, method, user string) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.set(method, user)
	}
}

// IdentitySink lets a middleware placed before authentication learn who the
// request was authenticated as. It carries only the method name and account
// label, never credentials. A request that was refused before it was
// identified leaves the sink empty.
type IdentitySink struct {
	mu           sync.Mutex
	method, user string
	role         Role
	nothing      bool
	refused      bool
	reason       string
	changes      []string
	onAdmit      func()
}

func (s *IdentitySink) refuse() {
	s.mu.Lock()
	s.refused = true
	s.mu.Unlock()
}

// Refused reports whether a token was not accepted or a role was refused.
func (s *IdentitySink) Refused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

// noteReason says why a sign-in was refused, or what was asked of the second
// factors, in words that are safe to keep.
func noteReason(ctx context.Context, reason string) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.mu.Lock()
		sink.reason = reason
		sink.mu.Unlock()
	}
}

// Reason is what noteReason was last given, or "".
func (s *IdentitySink) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// noteChanges has the request recorded once for each thing it changed, so that
// a long list is not cut short.
func noteChanges(ctx context.Context, changes []string) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.mu.Lock()
		sink.changes = changes
		sink.mu.Unlock()
	}
}

// Changes are what noteChanges was last given.
func (s *IdentitySink) Changes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changes
}

// noteRefusal reports that the request's token or role was refused.
func noteRefusal(ctx context.Context) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.refuse()
	}
}

// OnAdmit registers a function called once, when authentication admits the
// request (not when it refuses it), before the handler runs.
func (s *IdentitySink) OnAdmit(f func()) {
	s.mu.Lock()
	s.onAdmit = f
	s.mu.Unlock()
}

func (s *IdentitySink) admit() {
	s.mu.Lock()
	f := s.onAdmit
	s.onAdmit = nil
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

func (s *IdentitySink) set(method, user string) {
	s.mu.Lock()
	s.method, s.user = method, user
	s.mu.Unlock()
}

// Role is the role of the account that was identified, or 0.
func (s *IdentitySink) Role() Role {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.role
}

// Nothing reports that the request was accepted and changed nothing at all, such
// as signing out without a session, so it is not worth a record.
func (s *IdentitySink) Nothing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nothing
}

func noteRole(ctx context.Context, role Role) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.mu.Lock()
		sink.role = role
		sink.mu.Unlock()
	}
}

func noteNothing(ctx context.Context) {
	if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
		sink.mu.Lock()
		sink.nothing = true
		sink.mu.Unlock()
	}
}

// secureCookies says cookies are only for HTTPS: asked for, or known because
// --public-url is https.
func (a *Authenticator) secureCookies() bool {
	return a.secure || (a.public != nil && a.public.Scheme == "https")
}

// Get returns the authentication method (cookie, bearer, key or none)
// and account label, or empty strings when the request was not identified.
func (s *IdentitySink) Get() (method, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.method, s.user
}

// WithIdentitySink returns a context that records the identity set by Middleware.
func WithIdentitySink(ctx context.Context) (context.Context, *IdentitySink) {
	sink := &IdentitySink{}
	return context.WithValue(ctx, sinkKey{}, sink), sink
}

// IsOwner reports whether the request was authenticated as an owner: a browser
// session or an API token. The metrics key and unauthenticated development mode
// are not owners.
func IsOwner(r *http.Request) bool {
	return IsAccount(r) && RoleOf(r) == RoleOwner
}

// IsAccount reports whether the request is a person's or their token's, of any
// role. What the role reaches was decided by the route.
func IsAccount(r *http.Request) bool {
	info, ok := r.Context().Value(ctxKey{}).(requestInfo)
	return ok && (info.method == "cookie" || info.method == "bearer")
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// StaticURL is where the sign-in pages load a file under /static/ from. web,
// which serves those files, sets it to an address that changes with the content.
var StaticURL = func(name string) string { return "/static/" + name }

var staticFuncs = template.FuncMap{"static": func(name string) string { return StaticURL(name) }}

// signInPage is the card that signing in happens on.
func signInPage(title, body string) string {
	return `<!DOCTYPE html>
<html lang="en" data-theme="dark">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0, viewport-fit=cover">
<title>` + title + ` · Brine</title>
<meta name="theme-color" content="" data-from="--surface-bg">
<meta name="apple-mobile-web-app-title" content="Brine">
<link rel="manifest" href="/static/phone/app.webmanifest">
<link rel="icon" href="{{static "phone/sage-192.png"}}">
<link rel="apple-touch-icon" href="{{static "phone/sage-touch.png"}}">
<script src="{{static "theme.js"}}"></script>
<link href="{{static "theme.css"}}" rel="stylesheet">
<link href="{{static "vendor/brine.css"}}" rel="stylesheet">
</head>
<body class="login-page">
  <main class="login-card">
    <div class="login-brand"><span class="ui-shell-mark" aria-hidden="true">b.</span><span>brine</span></div>
` + body + `  </main>
</body>
</html>
`
}

var loginTemplate = template.Must(template.New("login").Funcs(staticFuncs).Parse(signInPage("Sign in", `    <h1 class="sr-only">Sign in</h1>
    {{if .Notice}}<p id="login-note" class="login-note" role="status">{{.Notice}}</p>{{else if .SignedOut}}<p id="login-note" class="login-note" role="status">You were signed out. What you had typed was not saved.</p>{{end}}
    {{if .Error}}<div class="ui-alert ui-alert-wrong" role="alert"><span class="ui-mark ui-mark-wrong" role="img" aria-label="Wrong"></span><p class="ui-alert-text">{{.Error}}</p></div>{{end}}
    {{if .SSO}}<a class="login-sso" href="{{.SSO}}">Sign in with SSO</a>
    <details class="login-more"{{if or .Error .First}} open{{end}}><summary>Use the owner password</summary>{{end}}
    <form method="post" action="/login">
    <input type="hidden" name="next" value="{{.Next}}">
    <label for="user">Username</label>
    <input id="user" name="user" autocomplete="username"{{with .User}} value="{{.}}"{{end}}{{if and (not .User) (or .Wrong (not .SSO))}} autofocus{{end}} required>
    <label for="password">Password</label>
    <input id="password" name="password" type="password" autocomplete="current-password"{{if .User}} autofocus{{end}} required>
    <button type="submit"{{if .SSO}} class="login-quiet"{{end}}>Sign in</button>
    </form>
    {{if .Wrong}}<p class="login-hint">{{if .Given}}Lost it? It is set where Brine is started: <span class="mono">BRINE_AUTH_PASSWORD</span> or <span class="mono">--auth-password</span>.{{else}}Lost it? Stop Brine and run <span class="mono">brine --reset-owner-password</span> <span class="mono">--data-dir &lt;dir&gt;</span> on its machine.{{end}}</p>
    {{else if .First}}<p class="login-hint">First time here? Brine printed the username and password when it started.</p>
    {{end}}{{if .SSO}}</details>{{end}}
`)))
