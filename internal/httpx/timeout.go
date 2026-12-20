// Package httpx holds HTTP helpers shared by the API and web packages.
package httpx

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

// Timeouts configures the two request classes Brine serves.
type Timeouts struct {
	// Default applies to ordinary read/write handlers.
	Default time.Duration
	// Lifecycle applies to deploy/teardown/git operations, which are bounded
	// by the detached command timeout rather than the HTTP request.
	Lifecycle time.Duration
}

// Timeout gives the request a deadline of d, or passes it through when d <= 0.
// A handler that has not answered by the deadline gets 504. Unlike chi's own
// Timeout, a handler that already answered keeps its answer, so the server does
// not log a superfluous WriteHeader.
func Timeout(d time.Duration) func(http.Handler) http.Handler {
	if d <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r.WithContext(ctx))
			if ctx.Err() == context.DeadlineExceeded && ww.Status() == 0 && ww.BytesWritten() == 0 {
				ww.WriteHeader(http.StatusGatewayTimeout)
			}
		})
	}
}

// Detached returns a context that survives client disconnects but still has a
// deadline. Use it for commands whose completion must not depend on the
// browser keeping the response open (deploys, teardowns, git operations).
func Detached(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx := context.WithoutCancel(parent)
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
