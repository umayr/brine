package audit

import (
	"context"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/umayr/brine/internal/auth"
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
	case "stack.deploy", "stack.down", "stack.stop", "stack.start", "stack.restart", "stack.teardown", "stack.delete",
		"stack.restore.confirm", "stack.git.pull", "stack.git.push", "stack.git.source", "stack.staging.confirm",
		"stack.secrets.confirm", "stack.secrets.migrate", "stack.secrets.remove", "container.start", "container.stop", "container.restart", "backup.run",
		"webhook.delivery.redeliver", "target.archive.metadata":
		return true
	}
	return strings.HasPrefix(action, "target.deploy.")
}

// ingressAction is the action for signed webhook trigger deliveries.
const ingressAction = "webhook.ingress"

// ExportPath is the audit export route; it is a read, recorded as audit.export.
const ExportPath = "/settings/audit/export"

// Middleware records every state-changing request. Install it before the
// authentication middleware so that refusals made by authentication itself
// (missing CSRF token, role refusal, invalid token) are recorded too; the
// identity is learned through an auth.IdentitySink, and the route is resolved
// against routes, so no handler needs to know about auditing.
//
// It reads only the method, the route pattern, route parameters named in the
// table, the request ID header, the peer address and the response status. It
// never reads the body, query string, cookies or authorization headers.
func Middleware(store *Store, routes chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cp := canonicalPath(r.URL.Path)
			if store == nil || !(mutating(r.Method) || (r.Method == http.MethodGet && cp == ExportPath)) {
				next.ServeHTTP(w, r)
				return
			}
			started := time.Now()
			ctx, sink := auth.WithIdentitySink(r.Context())
			note := &objectNote{}
			ctx = context.WithValue(ctx, objectNoteKey{}, note)
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			target := resolve(routes, r, cp)
			op := ""
			if StartsOperation(target.rule.Action) {
				sink.OnAdmit(func() {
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
				if e.Object == "" {
					e.Object = note.get()
				}
				store.Record(e)
			}()
			next.ServeHTTP(ww, r.WithContext(ctx))
			done = true
		})
	}
}

type objectNoteKey struct{}

type objectNote struct {
	mu     sync.Mutex
	object string
}

func (n *objectNote) get() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.object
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
	object = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, object)
	if r := []rune(object); len(r) > 128 {
		object = string(r[:128])
	}
	n.mu.Lock()
	n.object = object
	n.mu.Unlock()
}

type resolved struct {
	rule   Rule
	object string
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
	if r.Method == http.MethodGet {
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
		// Handled before routing (authentication, member and remote pages).
		if rule, ok := Routes[r.Method+" "+cp]; ok {
			return resolved{rule: rule}
		}
		if cp == "/remote" || strings.HasPrefix(cp, "/remote/") {
			return resolved{rule: Rule{Action: remoteFallback}}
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
	var parts []string
	// Only the host's ID is read from the query; nothing else in it is recorded.
	if host := r.URL.Query()["host"]; hostQuery[r.Method+" "+pattern] && len(host) == 1 && host[0] != "" {
		parts = append(parts, host[0])
	}
	for _, key := range rule.Object {
		if v := rctx.URLParam(key); v != "" {
			parts = append(parts, v)
		}
	}
	return resolved{rule: rule, object: strings.Join(parts, "/")}
}

func entryFor(r *http.Request, sink *auth.IdentitySink, t resolved, status int, at time.Time) Entry {
	method, user := sink.Get()
	e := Entry{Time: at, Actor: Anonymous, Untrusted: method == "", Action: t.rule.Action, Object: t.object, Status: status, RequestID: requestID(r)}
	if status != 0 {
		e.Result = resultOf(status)
		// A redirect to the sign-in page answers an unauthenticated request; it is a refusal.
		if method == "" && status >= 300 && status < 400 && t.rule.Action != "auth.login" && !t.signed {
			e.Result = ResultRefused
		}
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
