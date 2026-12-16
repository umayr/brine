package remoteui

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

type requireWriteDeadlineKey struct{}

// ProtectedRoutes dispatches to the protected remote handler. Mount this
// outside the server's global authentication middleware so that the handler's
// body limit runs before its single authentication/CSRF middleware. This
// constructor does not enable a server route or validate a backend.
func ProtectedRoutes(reads *Handler) (http.Handler, error) {
	if reads == nil || reads.auth == nil || !reads.auth.Enabled() {
		return nil, errors.New("remote routes require an enabled authenticator")
	}
	if _, ok := reads.backend.(ReadLeaseBackend); !ok {
		return nil, errors.New("remote routes require a request-scoped registry lease")
	}
	r := reads.Protected()
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if removedPath(req.URL.Path) {
			// SSH enrollment and environment reveal were removed.
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, req)
			return
		}
		req = req.WithContext(context.WithValue(req.Context(), requireWriteDeadlineKey{}, true))
		r.ServeHTTP(w, req)
	}), nil
}

func removedPath(p string) bool {
	switch p {
	case "/remote/enroll", "/remote/review", "/remote/enrollment", "/remote/reveal":
		return true
	}
	return strings.HasPrefix(p, "/remote/enrollment/") || strings.HasPrefix(p, "/remote/reveal/")
}
