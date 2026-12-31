package auth

import (
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Git asks for the addresses below /git/. They take a token as the password of
// HTTP Basic, whatever the user name, and nothing else: no session, no password
// of a person, and nobody without a token, also where sign-in is off. Which of
// them a token reaches is in routeRoles and limitedRoutes, as for every route.

const (
	gitPath = "/git/"

	// NoSuchStack is what a token is told of a stack that is not there, and of one
	// that is not its own.
	NoSuchStack = "There is no stack of this name for this token."

	gitRealm       = `Basic realm="Brine"`
	gitNoToken     = "Give a Brine API token as the password."
	gitNotReader   = "This token may not read the files. It needs the role deployer or owner, or the right plan or deploy for this stack."
	gitOnlyReading = "Only cloning and fetching are possible here. Nothing can be pushed."
)

// SetGit is startup-only: whether stacks can be cloned now. Without it they
// cannot.
func (a *Authenticator) SetGit(on func() bool) { a.gitOn = on }

// gitAddress reports whether r is for Git, by the path the router serves or the
// one that was sent.
func gitAddress(r *http.Request) bool {
	under := func(p string) bool { return strings.HasPrefix(path.Clean("/"+p)+"/", gitPath) }
	routed := ""
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		routed = rctx.RoutePath
	}
	if routed == "" {
		routed = r.URL.RawPath
	}
	return under(r.URL.Path) || under(routed)
}

// serveGit is Middleware for the addresses of Git. While cloning is off there is
// nothing at any of them.
func (a *Authenticator) serveGit(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if a == nil || a.gitOn == nil || !a.gitOn() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_, secret, _ := r.BasicAuth()
	if secret == "" {
		// Git asks without a login first, so this is nobody's failure.
		askForToken(w)
		return
	}
	// A wrong token counts as a wrong password does, but apart from those: a
	// machine that goes on asking with an old token must not refuse anyone beside
	// it the password. The attempt is taken before the token is looked at, and
	// given back when it is right.
	network := clientNetwork(r)
	if !a.allow(&a.gitTries, network) {
		noteRefusal(r.Context())
		http.Error(w, "Too many sign-ins from your address. Wait some minutes.", http.StatusTooManyRequests)
		return
	}
	info, expires, revoked, ok := a.whoseToken(secret)
	if !ok {
		if a.delay > 0 {
			time.Sleep(a.delay)
		}
		noteRefusal(r.Context())
		askForToken(w)
		return
	}
	a.giveBack(&a.gitTries, network)

	refuse := func(status int, why string) {
		noteIdentity(r.Context(), info.method, info.user)
		noteRole(r.Context(), info.role)
		noteRefusal(r.Context())
		http.Error(w, why, status)
	}
	route, _ := a.route(r)
	if _, served := routeRoles[route]; !served {
		refuse(http.StatusForbidden, gitOnlyReading)
		return
	}
	info, status, _ := a.judgeToken(r, info)
	switch status {
	case 0:
		serveBearer(w, r, next, info, expires, revoked)
	case http.StatusNotFound:
		refuse(status, NoSuchStack)
	default:
		refuse(status, gitNotReader)
	}
}

func askForToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", gitRealm)
	http.Error(w, gitNoToken, http.StatusUnauthorized)
}

// giveBack undoes one allow.
func (a *Authenticator) giveBack(t *attemptTable, key string) {
	a.attemptMu.Lock()
	defer a.attemptMu.Unlock()
	if att := t.attempts[key]; att != nil && att.count > 0 {
		att.count--
	}
}
