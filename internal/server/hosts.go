package server

import (
	"path/filepath"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// EnableHosts turns on the Hosts pages over the paired hosts, and ?host=<id> on
// the API's container and image routes. It is startup-only, before the server
// runs. Without it the pages answer 404, the navigation has no Hosts entry and
// the API answers 404 for any named host.
func (s *Server) EnableHosts(dir hosts.Directory, pairing hosts.Pairing) {
	s.web.EnableHosts(dir, pairing)
	// The records are kept below the data directory, so Brine's backup has them.
	s.web.EnableHostDeploys(hostdeploy.New(dir, hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")), s.secrets))
	s.mount.EnableHosts(dir)
	s.mount.SetHostStacks(hostStacks{s})
}
