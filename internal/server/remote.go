package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/remoteagent"
	"github.com/umayr/brine/internal/remoteui"
	"github.com/umayr/brine/internal/targetregistry"
	"github.com/umayr/brine/internal/web"
)

// prepareRemote runs only after validated opt-in. The optional dependencies
// permit synthetic end-to-end tests without connecting to a host or engine.
func (s *Server) prepareRemote(provider remoteui.ReadLeaseProvider) error {
	if !s.cfg.RemoteEnabled || s.authn == nil || !s.authn.Enabled() {
		return errors.New("remote requires explicit enablement and authentication")
	}
	registry, err := targetregistry.OpenExisting(s.cfg.RemoteRegistryDir)
	if err != nil {
		return errors.New("remote registry unavailable or insecure")
	}
	transport := remoteagent.Config{Timeout: s.cfg.RemoteTimeout}
	s.targetRegistry = registry
	if provider == nil {
		provider, err = remoteui.NewRegistryLeaseProvider(registry, transport)
		if err != nil {
			return err
		}
	}
	s.remoteReadLeases = provider
	backend, err := remoteui.NewReadBackend(registry, provider)
	if err != nil {
		return err
	}
	reads, err := remoteui.New(backend, s.authn)
	if err != nil {
		return err
	}
	// The remote pages render inside the same shell as the rest of Brine.
	reads.SetShell(s.web)
	remote, err := remoteui.ProtectedRoutes(reads)
	if err != nil {
		return err
	}
	var deploy http.Handler
	if s.store != nil {
		if s.remoteDeploy, err = remoteui.NewDeployment(s.authn, registry, s.store); err != nil {
			return err
		}
		if s.cfg.RemoteDeployCredentials != "" {
			credentials, e := remoteui.LoadDeploymentCredentials(s.cfg.RemoteDeployCredentials, s.cfg.DataDir)
			if e != nil {
				s.remoteDeploy.Close()
				return e
			}
			s.remoteDeploy.SetDeploymentCredentials(credentials)
		}
		s.remoteDeploy.SetShell(s.web)
		s.remoteDeploy.EnableGit(s.git)
		s.remoteDeploy.EnableSecrets(s.secrets, s.localSecrets)
		deploy = s.remoteDeploy.Protected()
	}
	local := s.base
	lifetime, cancel := context.WithCancel(context.Background())
	s.remoteCancel = cancel
	s.base = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/remote" || strings.HasPrefix(r.URL.Path, "/remote/") {
			if lifetime.Err() != nil {
				http.Error(w, "Remote access shutting down", http.StatusServiceUnavailable)
				return
			}
			ctx, cancelRequest := context.WithCancel(r.Context())
			stop := context.AfterFunc(lifetime, cancelRequest)
			defer func() { stop(); cancelRequest() }()
			if r.URL.Path == "/remote/archive/metadata" {
				s.metadata.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if deploy != nil && remoteui.IsDeploymentPath(r.URL.Path) {
				deploy.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			remote.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		local.ServeHTTP(w, r)
	})
	s.installAudit()
	s.web.EnableRemoteTargets(func(ctx context.Context) ([]web.RemoteTarget, error) {
		hosts, err := backend.Hosts(ctx)
		out := make([]web.RemoteTarget, 0, len(hosts))
		for _, h := range hosts {
			out = append(out, web.RemoteTarget{ID: h.ID, Name: h.Name, State: h.State, Legacy: h.Legacy})
		}
		return out, err
	})
	return nil
}
