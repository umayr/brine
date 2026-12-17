package server

import (
	"net/http"

	"github.com/umayr/brine/internal/agentlink"
)

// AcceptAgents sends agents' connections to agents. It is startup-only.
//
// They do not pass through Brine's sign-in: an agent has no account, and proves
// its key inside the connection instead.
func (s *Server) AcceptAgents(agents http.Handler) {
	next := s.base
	s.base = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == agentlink.Path {
			agents.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
	s.installAudit()
}
