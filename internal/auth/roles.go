package auth

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

// Role is what an account may do. Each role may do what the ones below it may.
type Role int

const (
	RoleViewer   Role = iota + 1 // sees what is running
	RoleDeployer                 // runs what owners already wrote
	RoleOwner                    // everything
)

var roleNames = map[Role]string{RoleViewer: "viewer", RoleDeployer: "deployer", RoleOwner: "owner"}

func (r Role) String() string {
	if r == rolePropose {
		return proposeRole
	}
	return roleNames[r]
}

// ParseRole reads a role's name.
func ParseRole(name string) (Role, bool) {
	for role, n := range roleNames {
		if n == name {
			return role, true
		}
	}
	return 0, false
}

// logsRole is who reads logs: containers' logs, deploy history and output, and
// Activity.
const logsRole = RoleViewer

// routeRoles is the lowest role for each route that is not the owner's, keyed
// "METHOD pattern" without a trailing slash. A route that is not here is the
// owner's. A change to who may do what is made here and nowhere else.
var routeRoles = map[string]Role{
	"POST /logout": RoleViewer,

	// What is running.
	"GET /":                                         RoleViewer,
	"GET /attention":                                RoleViewer,
	"GET /containers":                               RoleViewer,
	"GET /containers/{id}":                          RoleViewer,
	"GET /hosts":                                    RoleViewer,
	"GET /hosts/{id}":                               RoleViewer,
	"GET /hosts/{id}/containers/{cid}":              RoleViewer,
	"GET /resources":                                RoleViewer,
	"GET /resources/disk":                           RoleViewer,
	"GET /resources/images":                         RoleViewer,
	"GET /resources/networks":                       RoleViewer,
	"GET /resources/volumes":                        RoleViewer,
	"GET /web/networks/new":                         RoleDeployer,
	"POST /web/networks":                            RoleDeployer,
	"GET /settings":                                 RoleViewer, // Appearance
	"GET /settings/live-updates":                    RoleViewer,
	"GET /settings/logs":                            RoleViewer,
	"GET /stacks":                                   RoleViewer,
	"GET /stacks/{host}/{name}":                     RoleViewer,
	"GET /api/attention":                            RoleViewer,
	"GET /api/containers":                           RoleViewer,
	"GET /api/containers/{id}":                      RoleViewer,
	"GET /api/images":                               RoleViewer,
	"GET /api/disk-usage":                           RoleViewer,
	"GET /api/stacks":                               RoleViewer,
	"GET /api/stacks/{host}/{name}/updates":         RoleViewer,
	"GET /api/stacks/{host}/{name}/containers":      RoleViewer,
	"GET /api/stacks/{host}/{name}/snapshots":       RoleViewer,
	"GET /api/stacks/{host}/{name}/backup":          RoleViewer,
	"GET /api/stacks/{host}/{name}/update-rule":     RoleViewer,
	"GET /web/attention/count":                      RoleViewer,
	"GET /web/attention/hosts":                      RoleViewer,
	"GET /web/containers":                           RoleViewer,
	"GET /web/containers/{id}/metrics":              RoleViewer,
	"GET /web/dashboard":                            RoleViewer,
	"GET /web/usage":                                RoleViewer,
	"GET /web/disk":                                 RoleViewer,
	"GET /web/host-groups/{host}":                   RoleViewer,
	"GET /web/hosts/stream":                         RoleViewer,
	"GET /web/hosts/{host}/containers/{id}/metrics": RoleViewer,
	"GET /web/hosts/{host}/history":                 RoleViewer,
	"GET /web/hosts/{host}/summary":                 RoleViewer,
	"GET /web/hosts/{host}/usage":                   RoleViewer,
	"GET /web/images":                               RoleViewer,
	"GET /web/palette":                              RoleViewer,
	"GET /web/stacks":                               RoleViewer,
	"GET /web/stacks/{host}/{name}/containers":      RoleViewer,
	"GET /web/stacks/{host}/{name}/volumes":         RoleViewer,
	"GET /web/stacks/{host}/{name}/usage":           RoleViewer,
	"GET /web/stacks/{host}/{name}/drift":           RoleViewer,
	"GET /web/stacks/{host}/{name}/backups":         RoleViewer,
	"GET /web/stacks/{host}/{name}/job-tab":         RoleViewer,
	"GET /routines":                                 RoleViewer,
	"GET /routines/{id}":                            RoleViewer,
	"GET /web/routines/{id}":                        RoleViewer,
	"GET /stacks/{host}/{name}/move":                RoleViewer,
	"GET /web/stacks/{host}/{name}/move":            RoleViewer,
	"GET /api/stacks/{host}/{name}/move":            RoleViewer,
	"GET /api/groups":                               RoleViewer,
	"GET /api/foundations":                          RoleViewer,
	"GET /api/routines":                             RoleViewer,
	"GET /api/routines/{id}":                        RoleViewer,
	"GET /api/hosts/{host}":                         RoleViewer,
	"GET /web/hosts/{host}/maintenance":             RoleViewer,

	// What is hidden of Needs attention. A message of Brine itself is the
	// owner's, which the handler sees to.
	"GET /web/attention/hidden":  RoleViewer,
	"POST /web/attention/hidden": RoleDeployer,

	// Logs.
	"GET /activity":                              logsRole,
	"GET /api/containers/{id}/logs":              logsRole,
	"GET /web/containers/{id}/logs":              logsRole,
	"GET /web/hosts/{host}/containers/{id}/logs": logsRole,
	"GET /web/stacks/{host}/{name}/logs":         logsRole,
	// Saving is reading, sent as a form so that it is checked and audited.
	"POST /web/stacks/{host}/{name}/logs/save":                   logsRole,
	"GET /web/stacks/{host}/{name}/job-tab/{job}/runs/{run}/log": logsRole,
	"GET /web/stacks/{host}/{name}/host/history":                 logsRole,
	"GET /web/stacks/{host}/{name}/host/kept":                    logsRole,
	"GET /web/stacks/{host}/{name}/host/snapshots":               logsRole,
	"GET /web/stacks/{host}/{name}/host/output":                  logsRole,
	"GET /web/stacks/{host}/{name}/host/status":                  logsRole,
	"GET /web/stacks/{host}/{name}/host/waits":                   logsRole,
	"GET /api/stacks/{host}/{name}/containers/{container}/logs":  logsRole,
	"GET /api/stacks/{host}/{name}/requests":                     logsRole,
	"GET /api/stacks/{host}/{name}/requests/{id}":                logsRole,
	"GET /api/stacks/{host}/{name}/jobs":                         logsRole,
	"GET /api/stacks/{host}/{name}/waiting":                      logsRole,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs":              logsRole,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/log":    logsRole,

	// Source and plans: they show values. No route a deployer reaches evaluates
	// text sent with it, which reads every variable and can reach the network:
	// those are not here, so each is the owner's before its handler runs.
	"GET /api/stacks/{host}/{name}":                   RoleDeployer,
	"GET /api/stacks/{host}/{name}/files":             RoleDeployer,
	"GET /api/stacks/{host}/{name}/files/{filename}":  RoleDeployer,
	"GET /api/stacks/{host}/{name}/git":               RoleDeployer,
	"GET /api/stacks/{host}/{name}/versions":          RoleDeployer,
	"GET /api/stacks/{host}/{name}/versions/{number}": RoleDeployer,
	"GET /web/stacks/{host}/{name}/versions/{number}": RoleDeployer,
	"GET /api/stacks/{host}/{name}/plan":              RoleDeployer,
	"GET /api/stacks/{host}/{name}/validate":          RoleDeployer,
	"GET /web/stacks/{host}/{name}/download":          RoleDeployer,
	"GET /web/stacks/{host}/{name}/line-counts":       RoleDeployer,
	"GET /web/stacks/{host}/{name}/jobs":              RoleDeployer,
	// Who uses each file the Compose tab shows.
	"GET /web/stacks/{host}/{name}/used-by":         RoleDeployer,
	"POST /web/stacks/{host}/{name}/validate/saved": RoleDeployer,
	// A person's proposed change. The text sent is evaluated only as an agent's
	// is: with stand-ins for variables, reaching nothing. The handlers admit a
	// person whose line lets them propose, and no role or token.
	"POST /web/stacks/{host}/{name}/propose":          RoleDeployer,
	"POST /web/stacks/{host}/{name}/propose/check":    RoleDeployer,
	"POST /web/stacks/{host}/{name}/propose/withdraw": RoleDeployer,
	// A clone of the files and their versions, which only a token makes: see
	// serveGit. A push is the owner's, and so is not here: see judgePush.
	"GET /git/{host}/{name}.git/info/refs":        RoleDeployer,
	"POST /git/{host}/{name}.git/git-upload-pack": RoleDeployer,

	// Running what is already written. Some of their fields are the owner's:
	// see OwnerAct.
	"POST /api/containers/{id}/start":                           RoleDeployer,
	"POST /api/containers/{id}/stop":                            RoleDeployer,
	"POST /api/containers/{id}/restart":                         RoleDeployer,
	"POST /api/stacks/{host}/{name}/start":                      RoleDeployer,
	"POST /api/stacks/{host}/{name}/stop":                       RoleDeployer,
	"POST /api/stacks/{host}/{name}/restart":                    RoleDeployer,
	"POST /api/stacks/{host}/{name}/up":                         RoleDeployer,
	"POST /api/stacks/{host}/{name}/plan":                       RoleDeployer,
	"POST /api/stacks/{host}/{name}/apply":                      RoleDeployer,
	"POST /api/stacks/{host}/{name}/updates":                    RoleDeployer,
	"POST /web/stacks/{host}/{name}/updates":                    RoleDeployer,
	"POST /api/stacks/{host}/{name}/down":                       RoleDeployer,
	"POST /api/stacks/{host}/{name}/job":                        RoleDeployer,
	"DELETE /api/stacks/{host}/{name}/waiting":                  RoleDeployer,
	"POST /api/stacks/{host}/{name}/jobs/{job}/run":             RoleDeployer,
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop": RoleDeployer,
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":           RoleDeployer,
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":          RoleDeployer,
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":      RoleDeployer,
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":     RoleDeployer,
	"POST /api/stacks/{host}/{name}/recover":                    RoleDeployer,
	"POST /api/stacks/{host}/{name}/goback":                     RoleDeployer,
	"POST /api/stacks/{host}/{name}/update":                     RoleDeployer,
	"POST /api/stacks/{host}/{name}/update/pull":                RoleDeployer,
	"POST /api/stacks/{host}/{name}/backup":                     RoleDeployer,
	"POST /api/routines/{id}/plan":                              RoleDeployer,
	"POST /api/routines/{id}/start":                             RoleDeployer,
	"POST /api/routines/{id}/runs/{run}/continue":               RoleDeployer,
	"POST /api/routines/{id}/runs/{run}/stop":                   RoleDeployer,
	"POST /api/routines/{id}/runs/{run}/answer":                 RoleDeployer,
	"GET /web/routines/{id}/runs/{run}/items/{n}":               RoleDeployer,
	"POST /web/routines/{id}/plan":                              RoleDeployer,
	"POST /web/routines/{id}/start":                             RoleDeployer,
	"POST /web/routines/{id}/continue":                          RoleDeployer,
	"POST /web/routines/{id}/stop":                              RoleDeployer,
	"POST /web/routines/{id}/answer":                            RoleDeployer,
	"GET /web/hosts/{host}/stop-all":                            RoleDeployer,
	"POST /web/hosts/{host}/stop-all":                           RoleDeployer,
	"POST /web/hosts/{host}/bring-back":                         RoleDeployer,
	"POST /web/hosts/{host}/maintenance/stop":                   RoleDeployer,
	"POST /web/hosts/{host}/maintenance/dismiss":                RoleDeployer,
	"POST /api/hosts/{host}/stop-all":                           RoleDeployer,
	"POST /api/hosts/{host}/bring-back":                         RoleDeployer,
	"POST /api/stacks/{host}/{name}/git/pull":                   RoleDeployer,
	"POST /web/containers/{id}/start":                           RoleDeployer,
	"POST /web/containers/{id}/stop":                            RoleDeployer,
	"POST /web/containers/{id}/restart":                         RoleDeployer,
	"POST /web/hosts/{host}/containers/{id}/start":              RoleDeployer,
	"POST /web/hosts/{host}/containers/{id}/stop":               RoleDeployer,
	"POST /web/hosts/{host}/containers/{id}/restart":            RoleDeployer,
	"POST /web/stacks/{host}/{name}/backups/run":                RoleDeployer,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/run":          RoleDeployer,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/stop":         RoleDeployer,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/pause":        RoleDeployer,
	"POST /web/stacks/{host}/{name}/job-tab/{job}/resume":       RoleDeployer,
	"POST /web/stacks/{host}/{name}/save-tab/{service}/pause":   RoleDeployer,
	"POST /web/stacks/{host}/{name}/save-tab/{service}/resume":  RoleDeployer,
	"POST /web/stacks/{host}/{name}/git/pull":                   RoleDeployer,
	"POST /web/stacks/{host}/{name}/host/plan":                  RoleDeployer,
	"POST /web/stacks/{host}/{name}/host/apply":                 RoleDeployer,
	"GET /web/stacks/{host}/{name}/host/review":                 RoleDeployer,
	"POST /web/stacks/{host}/{name}/host/update-pull":           RoleDeployer,
	"POST /web/stacks/{host}/{name}/host/cancel":                RoleDeployer,
	"POST /web/stacks/{host}/{name}/host/discard":               RoleDeployer,
}

// personRoutes are also reached by anyone who signed in through the provider,
// whatever their role: everyone makes and revokes their own tokens.
var personRoutes = map[string]bool{
	"GET /settings/tokens":         true,
	"POST /settings/tokens":        true,
	"POST /settings/tokens/revoke": true,
}

// SetRoutes is startup-only: the router whose patterns name the request's route.
// Without it every route is the owner's. It is not given to New, as the router
// is made with the Authenticator's Middleware.
func (a *Authenticator) SetRoutes(routes chi.Routes) { a.routes = routes }

// permits reports whether role reaches the route r asks for. The path is read
// as the router reads it, so a spelling it routes elsewhere is judged as that.
func (a *Authenticator) permits(r *http.Request, role Role) bool {
	if role == rolePropose || a.proposing(r) {
		return false // see permitsProposal
	}
	if role >= RoleOwner {
		return true
	}
	// Signing out is served before and without the router. Only the address
	// itself is it; any other spelling is the route table's to judge.
	if r.Method == http.MethodPost && r.URL.RawPath == "" && r.URL.Path == "/logout" {
		return role >= RoleViewer
	}
	route, ok := a.route(r)
	if !ok {
		return false
	}
	need, listed := routeRoles[route]
	return listed && role >= need
}

// route names the route r asks for as the tables do.
func (a *Authenticator) route(r *http.Request) (string, bool) {
	match, ok := a.match(r)
	if !ok {
		return "", false
	}
	if match.RoutePattern() == "/" {
		return r.Method + " /", true
	}
	return r.Method + " " + strings.TrimSuffix(match.RoutePattern(), "/"), true
}

// routeStack is the stack that the address r asks for names.
func (a *Authenticator) routeStack(r *http.Request) (host, name string, ok bool) {
	match, ok := a.match(r)
	if !ok || !slices.Contains(match.URLParams.Keys, "name") {
		return "", "", false
	}
	return match.URLParam("host"), match.URLParam("name"), true
}

func (a *Authenticator) match(r *http.Request) (*chi.Context, bool) {
	if a.routes == nil {
		return nil, false
	}
	routePath := ""
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		routePath = rctx.RoutePath
	}
	if routePath == "" {
		if routePath = r.URL.RawPath; routePath == "" {
			routePath = r.URL.Path
		}
	}
	match := chi.NewRouteContext()
	return match, a.routes.Match(match, r.Method, routePath)
}

// ContextRole is the role of the signed-in account that ctx's request is from.
// Work Brine does on its own has none.
func ContextRole(ctx context.Context) (Role, bool) {
	info, ok := ctx.Value(ctxKey{}).(requestInfo)
	if !ok || info.role == 0 {
		return 0, false
	}
	return info.role, true
}

// RoleOf is the request's role, or 0 when it has no account.
func RoleOf(r *http.Request) Role {
	role, _ := ContextRole(r.Context())
	return role
}

// Standing returns a check of whether the account that sent r may still do
// what needs role, for work that goes on after the request. It is false once
// their session ended (sign-out, a changed role, a disabled person) or their
// token was revoked or has expired.
func (a *Authenticator) Standing(r *http.Request, role Role) func() bool {
	info, _ := r.Context().Value(ctxKey{}).(requestInfo)
	// still is whether lines give role on the stack they were admitted for.
	still := func(lines []Line) bool {
		covered := a.resolve(lines)
		switch {
		case info.heldStack != nil:
			return covered.level(info.heldStack.ID, info.heldStack.Made).role() >= role
		case covered.all > 0:
			return covered.all.role() >= role
		}
		return role <= min(RoleViewer, mostRole(lines))
	}
	switch info.method {
	case "none":
		return func() bool { return true }
	case "cookie":
		sess := a.sessionFromRequest(r)
		live := func() bool {
			if sess == nil {
				return false
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			return sess.life.Err() == nil && a.now().Before(sess.expires) && (sess.lined || sess.role >= role)
		}
		return func() bool {
			return live() && (!sess.lined || still(a.linesOf(sess.person)))
		}
	case "bearer":
		token := bearerToken(r)
		return func() bool {
			if _, owner, _ := a.tokenIdentity(token); owner {
				return true
			}
			_, _, now, proposer, lines, _, _, ok := a.personalToken(token)
			return ok && proposer == nil && now >= role && (lines == nil || still(lines))
		}
	}
	return func() bool { return false }
}

// OwnerAct is asked where a request a deployer may send asks for something only
// an owner may do. It reports whether to go on, and records a refusal for the
// audit log. Work Brine does on its own, which has no account, goes on.
func OwnerAct(ctx context.Context) bool {
	if role, ok := ContextRole(ctx); ok && role < RoleOwner {
		if sink, ok := ctx.Value(sinkKey{}).(*IdentitySink); ok {
			sink.refuse()
		}
		return false
	}
	return true
}

// SeesValues reports whether r may be shown what a stack's source holds. A
// request from no account is not held back here.
func SeesValues(r *http.Request) bool {
	role, ok := ContextRole(r.Context())
	return !ok || role >= RoleDeployer
}
