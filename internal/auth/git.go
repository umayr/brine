package auth

import (
	"context"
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

	gitRealm     = `Basic realm="Brine"`
	gitNoToken   = "Give a Brine API token as the password."
	gitNotReader = "This token may not read the files. It needs the role deployer or owner, or the right plan or deploy for this stack."
	gitOnly      = "Only cloning, fetching and pushing are possible here."

	// receiveRoute takes a push, which begins where a fetch does: see pushes.
	receiveRoute = "POST /git/{host}/{name}.git/git-receive-pack"
)

// GitNotWriter is what a token that may not change the files is told.
const GitNotWriter = "This token may not change the files."

// mayPush reports whether info's token may push. A push changes the files, as
// saving them does: the owner's to do, with the API token or one of the role
// owner, which no limited token has.
func mayPush(info requestInfo) bool {
	return info.method == "bearer" && info.limit == nil && info.proposer == nil && info.role >= RoleOwner
}

type pushKey struct{}

// GitOff refuses a push that Git access was turned off under.
const GitOff = "Git access has been turned off."

// StillMayPush asks again whether the push of ctx may change the files, and says
// why not: Git access may have been turned off, or its token revoked or
// replaced, or its person disabled or given less, while the push was received
// and checked.
func StillMayPush(ctx context.Context) (why string) {
	still, ok := ctx.Value(pushKey{}).(func() string)
	if !ok {
		return GitNotWriter
	}
	return still()
}

// pushes reports whether r, of route, is a request of a push.
func pushes(r *http.Request, route string) bool {
	return route == receiveRoute ||
		route == "GET /git/{host}/{name}.git/info/refs" && r.URL.Query().Get("service") == "git-receive-pack"
}

// SetGit is startup-only: whether Git has access to the stacks now. Without it
// it has none.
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

// serveGit is Middleware for the addresses of Git. While access with Git is off there is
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
	info, expires, revoked, ok := a.gitToken(secret)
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
	if _, served := routeRoles[route]; !served && route != receiveRoute {
		refuse(http.StatusForbidden, gitOnly)
		return
	}
	if pushes(r, route) {
		if !mayPush(info) {
			refuse(http.StatusForbidden, GitNotWriter)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), pushKey{}, func() string {
			if !a.gitOn() {
				return GitOff
			}
			if now, _, _, ok := a.gitToken(secret); !ok || !mayPush(now) {
				return GitNotWriter
			}
			return ""
		}))
	}
	switch {
	case info.method == "key": // reads /metrics and nothing else
		refuse(http.StatusForbidden, gitNotReader)
		return
	case info.limit != nil:
		switch status, _ := a.permitsLimited(r, info.limit); status {
		case 0:
		case http.StatusNotFound:
			refuse(status, NoSuchStack)
			return
		default:
			refuse(status, gitNotReader)
			return
		}
	case info.proposer != nil || !a.permits(r, info.role):
		refuse(http.StatusForbidden, gitNotReader)
		return
	}
	if info.ownerKey { // it does not end
		next.ServeHTTP(w, r.WithContext(withInfo(r.Context(), info)))
		return
	}
	serveBearer(w, r, next, info, expires, revoked)
}

func askForToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", gitRealm)
	http.Error(w, gitNoToken, http.StatusUnauthorized)
}

// gitToken is whose secret is, of every kind of token there is.
func (a *Authenticator) gitToken(secret string) (info requestInfo, expires time.Time, revoked context.Context, ok bool) {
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
	actor, holder, role, proposer, expires, revoked, ok := a.personalToken(secret)
	if !ok {
		return requestInfo{}, expires, nil, false
	}
	return requestInfo{method: "bearer", user: actor, role: role, holder: holder, proposer: proposer, token: a.tokenID(secret)}, expires, revoked, true
}

// giveBack undoes one allow.
func (a *Authenticator) giveBack(t *attemptTable, key string) {
	a.attemptMu.Lock()
	defer a.attemptMu.Unlock()
	if att := t.attempts[key]; att != nil && att.count > 0 {
		att.count--
	}
}
