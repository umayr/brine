package audit

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// Unmapped is the action recorded for a state-changing route that has no entry
// in the route table. A test fails when any registered route would use it.
const Unmapped = "request.unmapped"

// Unmatched is the action recorded for a state-changing request that matched no route.
const Unmatched = "request.unmatched"

func mutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// StartsOperation reports whether a request with this action starts a long or
// consequential operation. Those write a "started" entry before the handler
// runs, so a crash mid-operation still leaves a record, and a result entry after.
func StartsOperation(action string) bool {
	switch action {
	case "stack.deploy", "stack.down", "stack.stop", "stack.start", "stack.restart", "stack.teardown", "stack.data_restore", "stack.data_accept", "stack.job", "stack.job.stop", "stack.delete",
		"stack.restore.confirm", "stack.git.pull", "stack.git.push", "stack.git.source",
		"container.start", "container.stop", "container.restart", "backup.run",
		"webhook.delivery.redeliver":
		return true
	}
	return false
}

// ingressAction is the action for signed webhook trigger deliveries.
const ingressAction = "webhook.ingress"

// ExportPath is the audit export route; it is a read, recorded as audit.export.
const ExportPath = "/settings/audit/export"

// agentPath starts the routes of the tokens agents have. Their reads are
// recorded too.
const agentPath = "/api/agent/"

// SignInPath is where a sign-in provider sends the browser back. It is a GET
// that signs someone in, so it is recorded like a change.
const SignInPath = "/login/oidc/callback"

// gitPath starts the addresses Git asks for. What one of them is asked for
// without a login is not recorded: every Git client does that first.
const gitPath = "/git/"

// gitStack is how a route of Git names a stack.
const gitStack = gitPath + "{host}/{name}.git"

// beginsFetch reports whether cp is where a clone or a fetch with Git begins,
// which is a GET that gives out a stack's source.
func beginsFetch(cp string) bool {
	return strings.HasPrefix(cp, gitPath) && strings.HasSuffix(cp, "/info/refs")
}

// namesStack reports whether pattern names a stack by its host and name.
func namesStack(pattern string) bool {
	return strings.Contains(pattern, stackAddress) || strings.HasPrefix(pattern, gitStack)
}

// signsIn reports whether r is that request and Brine answers it.
func signsIn(routes chi.Routes, r *http.Request, cp string) bool {
	return r.Method == http.MethodGet && cp == SignInPath && routes != nil && routes.Match(chi.NewRouteContext(), r.Method, cp)
}

// Middleware records every state-changing request. Install it before the
// authentication middleware so that refusals made by authentication itself
// (missing CSRF token, role refusal, invalid token) are recorded too; the
// identity is learned through an auth.IdentitySink, and the route is resolved
// against routes, so no handler needs to know about auditing.
//
// It reads only the method, the route pattern, route parameters named in the
// table, the request ID header, the peer address and the response status. It
// never reads the body, cookies or authorization headers, and of a query string
// only the few values that say what is asked for.
func Middleware(store *Store, routes chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cp := canonicalPath(r.URL.Path)
			if store == nil || !(mutating(r.Method) || (r.Method == http.MethodGet && (cp == ExportPath || strings.HasPrefix(cp, agentPath) || beginsFetch(cp))) || signsIn(routes, r, cp)) {
				serveRead(store, routes, next, w, r)
				return
			}
			started := time.Now()
			ctx, sink := auth.WithIdentitySink(r.Context())
			note := &objectNote{stackIDOf: store.stackID}
			ctx = context.WithValue(ctx, objectNoteKey{}, note)
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			target := resolve(routes, r, cp)
			// Before the handler runs, as it may delete the stack.
			store.place(&target)
			op := ""
			if StartsOperation(target.rule.Action) {
				sink.OnAdmit(func() {
					// An account whose requests keep failing starts nothing for a
					// moment, so that what it did before is not pushed out by the
					// records of what it starts. Owners are not held back.
					if role := sink.Role(); role != 0 && role < auth.RoleOwner {
						if _, user := sink.Get(); store.limited(user) {
							note.hold()
							return
						}
					}
					op = NewOp() // set before the handler runs; read after it returns
					e := entryFor(r, sink, target, 0, started)
					e.Result, e.Op = ResultStarted, op
					store.Record(e)
				})
			}
			done := false
			defer func() {
				status := ww.Status()
				if !done { // the handler panicked; the recoverer will answer 500
					status = http.StatusInternalServerError
				} else if status == 0 {
					status = http.StatusOK
				}
				e := entryFor(r, sink, target, status, started)
				e.Op = op
				note.fill(&e)
				if ww.Header().Get(failedHeader) != "" && e.Result == ResultAccepted {
					e.Result = ResultInvalid
				}
				if note.held() {
					refused(&e)
				}
				if reason := sink.Reason(); reason != "" {
					e.Object = noteText(reason)
				}
				if sink.Refused() {
					refused(&e)
				}
				if (sink.Nothing() || note.quiet()) && e.Result == ResultAccepted {
					return
				}
				if method, _ := sink.Get(); method == "" && !sink.Refused() && strings.HasPrefix(cp, gitPath) {
					return
				}
				if note.repeats() && e.Result == ResultAccepted {
					store.recordRepeat(e)
					return
				}
				if changes := sink.Changes(); len(changes) > 0 {
					for _, change := range changes {
						one := e
						one.Object = noteText(change)
						store.Record(one)
					}
					return
				}
				for _, o := range note.each {
					one := e
					one.Object, one.Host = o.name, o.host
					// Each is its own stack, not the one noted last.
					if !o.container {
						one.Stack, one.StackID = "", ""
						if o.made {
							one.Stack, one.StackID = o.name, store.stackID(o.host, o.name)
						}
					}
					if !o.made && e.Result == ResultAccepted {
						one.Result = ResultInvalid
					}
					store.Record(one)
				}
				if len(note.each) > 0 {
					return
				}
				store.Record(e)
			}()
			next.ServeHTTP(ww, r.WithContext(ctx))
			done = true
		})
	}
}

// refusedRead is the action for a read that was refused its token or role.
const refusedRead = "auth.refused"

// serveRead serves a request that changes nothing, and records it only when its
// token or role was refused.
func serveRead(store *Store, routes chi.Routes, next http.Handler, w http.ResponseWriter, r *http.Request) {
	if store == nil {
		next.ServeHTTP(w, r)
		return
	}
	started := time.Now()
	ctx, sink := auth.WithIdentitySink(r.Context())
	ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
	next.ServeHTTP(ww, r.WithContext(ctx))
	if !sink.Refused() {
		return
	}
	// The route's pattern, never the path or query that was asked for.
	t := resolved{rule: Rule{Action: refusedRead}}
	rctx := chi.NewRouteContext()
	if routes != nil && routes.Match(rctx, r.Method, canonicalPath(r.URL.Path)) {
		t.object, t.stack = rctx.RoutePattern(), rctx.URLParam("name")
		if namesStack(t.object) {
			t.hostName = rctx.URLParam("host")
		}
		store.place(&t)
	}
	e := entryFor(r, sink, t, ww.Status(), started)
	refused(&e)
	store.Record(e)
}

// refused marks an entry whose token or role was not accepted, and limits it so
// that refusals cannot push the history out. An account below owner is limited
// by itself, so that nobody else can use up the room its refusals are kept in;
// anything else is held to the limit of strangers.
func refused(e *Entry) {
	e.Result = ResultRefused
	if e.Below != "" {
		e.Refusal = true
		return
	}
	e.Untrusted = true
}

// Throttle answers a request that was not let start. Install it after the
// authentication middleware, which is where a request is admitted.
func Throttle(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, ok := r.Context().Value(objectNoteKey{}).(*objectNote); ok && n.held() {
			w.Header().Set("Retry-After", strconv.Itoa(int(anonymousEvery/time.Second)))
			http.Error(w, "Too many requests failed. Wait a moment, then try again. Nothing was done.", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Refused marks the request being audited as refused, for one whose answer says
// so under a status that does not. Outside an audited request it does nothing.
func Refused(ctx context.Context) {
	if n, ok := ctx.Value(objectNoteKey{}).(*objectNote); ok {
		n.mu.Lock()
		n.refused = true
		n.mu.Unlock()
	}
}

// failedHeader marks an answer that says in its page that the request failed,
// under a status that says it did not.
const failedHeader = "Brine-Failed"

// Failed marks the answer being written to w as a failure for the log.
func Failed(w http.ResponseWriter) { w.Header().Set(failedHeader, "1") }

type objectNoteKey struct{}

type objectNote struct {
	mu                    sync.Mutex
	refused               bool // see Refused
	object                string
	host, stack, revision string
	stackID               store.StackID
	stackIDOf             func(host, name string) store.StackID
	options, volumes      []string
	author                string
	unrecorded, stopped   bool
	repeated              bool
	each                  []madeObject
}

type madeObject struct {
	host string
	name string
	made bool
	// container is set for one of the request's stack.
	container bool
}

// NoteEach adds a stack of a request that acts on several, on the host it is
// for, "" being this machine, and whether it was done. The request is then
// recorded once for each of them. Outside an audited request it does nothing.
func NoteEach(ctx context.Context, host, stack string, made bool) {
	noteEach(ctx, madeObject{host: host, name: stack, made: made})
}

// NoteContainer is NoteEach for a container that a request about one stack acts
// on: its entry names that stack.
func NoteContainer(ctx context.Context, host, name string) {
	noteEach(ctx, madeObject{host: host, name: name, made: true, container: true})
}

func noteEach(ctx context.Context, o madeObject) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	o.host, o.name = noteText(cmp.Or(o.host, LocalHost)), noteText(o.name)
	n.mu.Lock()
	n.each = append(n.each, o)
	n.mu.Unlock()
}

func (n *objectNote) hold() {
	n.mu.Lock()
	n.stopped = true
	n.mu.Unlock()
}

func (n *objectNote) held() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.stopped
}

func (n *objectNote) quiet() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.unrecorded
}

// Quiet leaves the request being audited out of the log if it is accepted: for a
// request the page makes by itself, many times over, that changes nothing. A
// refusal or a failure is still recorded. Outside an audited request it does
// nothing.
func Quiet(ctx context.Context) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	n.unrecorded = true
	n.mu.Unlock()
}

// fill completes e with what the handler noted. What the route itself names
// comes first; a note only fills what it left empty.
func (n *objectNote) fill(e *Entry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.refused {
		e.Result = ResultRefused
	}
	if e.Object == "" {
		e.Object = n.object
	}
	if e.Host == "" {
		e.Host = n.host
	}
	if e.Stack == "" {
		e.Stack, e.StackID = n.stack, n.stackID
	}
	if e.Revision == "" {
		e.Revision = n.revision
	}
	for _, o := range n.options {
		if !slices.Contains(e.Options, o) {
			e.Options = append(slices.Clip(e.Options), o)
		}
	}
	e.Volumes = n.volumes
	e.Author = n.author
}

// NoteVolumes names the volumes the request being audited was sent to delete.
// Outside an audited request it does nothing.
func NoteVolumes(ctx context.Context, names []string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	n.volumes = slices.Clone(names)
	n.mu.Unlock()
}

// NoteAuthor names whose draft the request being audited accepts or discards.
// Outside an audited request it does nothing.
func NoteAuthor(ctx context.Context, author string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	n.author = noteText(author)
	n.mu.Unlock()
}

// NoteOption records a consequential option the request asked for in its body,
// such as "emergency" or "force", where the route and query cannot show it. Pass
// a fixed word, never a value a person typed. Outside an audited request it does
// nothing.
func NoteOption(ctx context.Context, option string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.options) < 4 && !slices.Contains(n.options, option) {
		n.options = append(n.options, noteText(option))
	}
}

func noteText(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if r := []rune(v); len(r) > 128 {
		v = string(r[:128])
	}
	return v
}

// NoteObject names the object of the request being audited when no route
// parameter does, such as a name sent in the body. Only call it with a value that
// is safe to keep in the log: never a secret. It is cut at 128 characters and
// loses control characters. Outside an audited request it does nothing.
func NoteObject(ctx context.Context, object string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	n.object = noteText(object)
	n.mu.Unlock()
}

// NotePath is NoteObject for a path in a stack's data, up to maxDataPath bytes.
// One that is longer keeps its end.
func NotePath(ctx context.Context, path string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	if cut := len(path) - maxDataPath; cut > 0 {
		path = "…" + strings.ToValidUTF8(path[cut+len("…"):], "")
	}
	n.mu.Lock()
	n.object = path
	n.mu.Unlock()
}

// stackAddress is how a route names a stack.
const stackAddress = "stacks/{host}/{name}"

// NoteMade names the stack the request being audited made, which had no ID when
// the request came.
func NoteMade(ctx context.Context, host, name string, id store.StackID) {
	if n, ok := ctx.Value(objectNoteKey{}).(*objectNote); ok {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.host = noteText(cmp.Or(host, LocalHost))
		n.stack, n.stackID = noteText(name), id
	}
}

// NoteTarget names the host, stack and source revision of the request being
// audited, when its route does not: a stack's host, or the revision a deploy
// sends. An empty argument leaves that field as it was, but a stack's host is ""
// on this machine. Only pass identifiers:
// never a secret. Outside an audited request it does nothing.
func NoteTarget(ctx context.Context, host, stack, revision string) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if host != "" {
		n.host = noteText(host)
	}
	if stack != "" {
		n.host = noteText(cmp.Or(host, LocalHost))
		n.stack, n.stackID = noteText(stack), n.stackIDOf(host, stack)
	}
	if revision != "" {
		n.revision = noteText(revision)
	}
}

type resolved struct {
	// hostName is what a stack's address calls its host.
	hostName string
	rule     Rule
	object   string
	// host and stack are what the route names; options are the flags it asked for.
	host, stack string
	stackID     store.StackID
	options     []string
	// signed is a webhook delivery: authenticated by signature, not by an account.
	signed bool
}

// canonicalPath is the path the router will serve. chi's CleanPath middleware
// cleans only its routing path, never r.URL.Path, so "//api/backup",
// "/api/./backup", "/api/backup/" and "/static/../api/backup" all reach the same
// handler. Every audit decision uses this one cleaned form.
func canonicalPath(p string) string {
	if p == "" {
		return "/"
	}
	return path.Clean("/" + p)
}

// ingressShape reports the exact path the server's webhook ingress serves:
// /hooks/trg_ plus 32 lowercase hex digits. It is checked on the raw path, as
// the server does, so a spelling the ingress would not serve is not ingress.
func ingressShape(p string) bool {
	id, ok := strings.CutPrefix(p, "/hooks/trg_")
	if !ok || len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func resolve(routes chi.Routes, r *http.Request, cp string) resolved {
	if r.Method == http.MethodGet && cp == SignInPath {
		return resolved{rule: Rule{Action: "auth.sso"}}
	}
	if r.Method == http.MethodGet && cp == ExportPath {
		return resolved{rule: Rule{Action: "audit.export"}}
	}
	if r.Method == http.MethodPost && ingressShape(r.URL.Path) {
		// The trigger id is an identifier, not a credential; the signature, headers
		// and payload are never read here. Whether the delivery was verified is
		// known only from the response (202).
		return resolved{rule: Rule{Action: ingressAction}, object: strings.TrimPrefix(r.URL.Path, "/hooks/"), signed: true}
	}
	rctx := chi.NewRouteContext()
	if routes == nil || !routes.Match(rctx, r.Method, cp) {
		// Handled before routing (authentication and member pages).
		if rule, ok := Routes[r.Method+" "+cp]; ok {
			return resolved{rule: rule}
		}
		return resolved{rule: Rule{Action: Unmatched}}
	}
	pattern := strings.TrimSuffix(rctx.RoutePattern(), "/")
	if pattern == "/static/*" {
		return resolved{rule: Rule{Action: "static.request"}}
	}
	rule, ok := Routes[r.Method+" "+pattern]
	if !ok {
		return resolved{rule: Rule{Action: Unmapped}}
	}
	key := r.Method + " " + pattern
	// Git begins a push at the address where it begins a fetch, and says which in
	// the query. A push is a save.
	if key == "GET "+gitStack+"/info/refs" && r.URL.Query().Get("service") == "git-receive-pack" {
		rule.Action = "stack.update"
	}
	out := resolved{rule: rule, stack: rctx.URLParam("name")}
	if namesStack(pattern) {
		out.hostName = rctx.URLParam("host")
	}
	var parts []string
	// Only the host's ID and the named flags are read from the query, never
	// anything else in it.
	query := r.URL.Query()
	if hostQuery[key] {
		if host := query["host"]; len(host) == 1 && host[0] != "" {
			parts = append(parts, host[0])
			out.host = host[0]
		} else if len(host) == 0 {
			out.host = LocalHost
		}
	}
	for _, flag := range optionQuery[key] {
		// As the handler reads it: only "true" asks for the option.
		if query.Get(flag) == "true" {
			out.options = append(out.options, flag)
		}
	}
	switch {
	case out.hostName != "": // Store.place reads the name back.
	case rctx.URLParam("host") != "":
		out.host = rctx.URLParam("host")
	case strings.HasPrefix(pattern, "/hosts/{id}"):
		out.host = rctx.URLParam("id")
	case localRoutes[key]:
		out.host = LocalHost
	}
	for _, name := range rule.Object {
		if v := rctx.URLParam(name); v != "" {
			parts = append(parts, v)
		}
	}
	out.object = strings.Join(parts, "/")
	return out
}

func entryFor(r *http.Request, sink *auth.IdentitySink, t resolved, status int, at time.Time) Entry {
	method, user := sink.Get()
	e := Entry{Time: at, Actor: Anonymous, Untrusted: method == "", Action: t.rule.Action, Object: t.object, Host: t.host, Stack: t.stack, StackID: t.stackID, Options: t.options, Status: status, RequestID: requestID(r)}
	if status != 0 {
		e.Result = resultOf(status)
		// A redirect to the sign-in page answers an unauthenticated request; it is a refusal.
		if method == "" && status >= 300 && status < 400 && t.rule.Action != "auth.login" && !t.signed {
			e.Result = ResultRefused
		}
	}
	if role := sink.Role(); role != 0 && role < auth.RoleOwner {
		e.Below = role.String()
	}
	if method != "" {
		e.Via = method
		if user != "" {
			e.Actor = user
		}
	}
	// A delivery is attributed to its signature only when it was verified and
	// accepted (202). A failed one stays anonymous and refused, and an identified
	// operator is never overwritten.
	if t.signed && method == "" && status == http.StatusAccepted {
		e.Actor, e.Via, e.Untrusted = "webhook", "signature", false
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		e.Remote = host
	}
	return e
}

func resultOf(status int) string {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusTooManyRequests:
		return ResultRefused
	case status >= 500:
		return ResultError
	case status >= 400:
		return ResultInvalid
	}
	return ResultAccepted
}

// requestID returns an inbound request ID only when it is a short token.
func requestID(r *http.Request) string {
	id := r.Header.Get("X-Request-Id")
	if len(id) == 0 || len(id) > 64 {
		return ""
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return ""
		}
	}
	return id
}
