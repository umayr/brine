package server

import "github.com/umayr/brine/internal/hosts"

// EnableHosts turns on the Hosts pages over the paired hosts, and ?host=<id> on
// the API's container and image routes. It is startup-only, before the server
// runs. Without it the pages answer 404, the navigation has no Hosts entry and
// the API answers 404 for any named host.
func (s *Server) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	s.web.EnableHosts(dir, pairing)
	s.mount.EnableHosts(dir)
}
