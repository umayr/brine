package server

import (
	"net/http"

	"github.com/umayr/brine/internal/auth"
)

// tellToken tells a token, once it is admitted, which release answers and what
// the token acts as: brinectl says both to its user. Nobody else is told.
func tellToken(version string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if actsAs := auth.TokenActsAs(r.Context()); actsAs != "" {
				w.Header().Set("Brine-Version", version)
				w.Header().Set("Brine-Token", actsAs)
			}
			next.ServeHTTP(w, r)
		})
	}
}
