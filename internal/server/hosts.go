package server

import "github.com/umayr/brine/internal/hosts"

// EnableHosts turns on the Hosts pages over the paired hosts. It is startup-only,
// before the server runs. Without it the pages answer 404 and the navigation has
// no Hosts entry.
func (s *Server) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	s.web.EnableHosts(dir, pairing)
}
