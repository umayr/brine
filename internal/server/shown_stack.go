package server

import (
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// A stack's page says which stack it shows, as "host/name ID", with each of its
// requests: in a header, or in a field where a plain form or an event stream
// takes none. See layout.html.
const (
	shownHeader = "X-Brine-Stack"
	shownField  = "_stack"
	shownOther  = "This page shows another stack now. Reload it."
)

// shownStack refuses a request of a signed-in page once the address it shows a
// stack at is another stack's, as after two hosts swapped names or a new stack
// took the address of one that moved. It asks about the page, not about what the
// request addresses, so that it holds for a container's console too. An API
// client and a token say nothing of a page, and nothing changes for them. Signing
// out always works. A stack the person may not see is as one that is not there,
// so that this does not tell which names are taken.
func (s *Server) shownStack(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		said := r.Header.Get(shownHeader)
		// A plain form's fields are read by now, for its CSRF token. No handler
		// is given the field.
		if r.PostForm.Has(shownField) {
			said = r.PostForm.Get(shownField)
			r.PostForm.Del(shownField)
			r.Form.Del(shownField)
		}
		if q := r.URL.Query(); q.Has(shownField) {
			said = q.Get(shownField)
			q.Del(shownField)
			r.URL.RawQuery = q.Encode()
		}
		at, id, _ := strings.Cut(said, " ")
		if said != "" && r.URL.Path != "/logout" && auth.CookieAuthenticated(r) {
			// An address with no stack, or one that cannot be read, is answered
			// as it is to anyone.
			if st, err := hosts.FindAt(s.Stacks, hostNames{s}, at); err == nil && st.ID != store.StackID(id) && auth.MayStack(r.Context(), st.ID, st.CreatedAt) {
				if strings.HasPrefix(r.URL.Path, "/api/") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":"` + shownOther + `","code":"not_deleted"}`))
					return
				}
				http.Error(w, shownOther, http.StatusConflict)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
