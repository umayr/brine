package httpx

import "net/http"

// PageHeaders sets, for every answer, what a browser may do with it. A handler
// may set its own instead.
func PageHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentPolicy(""))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// Brine itself reads it, to go back to the page a form was sent from.
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// ContentPolicy lets a page run Brine's own script files, and the scripts in it
// that carry nonce. Nothing in the page's attributes runs, and nothing is loaded
// from or sent to another address. The editor and the console write style
// elements, so styles are not limited.
func ContentPolicy(nonce string) string {
	scripts := "'self'"
	if nonce != "" {
		scripts += " 'nonce-" + nonce + "'"
	}
	return "default-src 'self'; script-src " + scripts + "; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}
