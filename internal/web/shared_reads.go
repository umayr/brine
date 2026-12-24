package web

import (
	"net/http"

	"github.com/umayr/brine/internal/engine"
)

// SharedReads lets the pages that are open together share their engine reads. A
// request that only reads may be answered by one; any other may change an
// engine, so nothing read before it is served after it.
func SharedReads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r.WithContext(engine.SharedRead(r.Context())))
			return
		}
		defer engine.Changing()()
		next.ServeHTTP(w, r)
	})
}
