package server

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
)

// installSecrets makes the store of managed secret bindings. Provider access
// and broker protection are added by Run; the files are written by the stack's
// host, Brine's own agent for a stack on this machine.
func (s *Server) installSecrets() {
	s.secrets = secretfiles.NewManager(secretfiles.NewStore(s.cfg.DataDir, s.store))
}

// openSecretSources opens the providers managed bindings use and the retired
// broker's state, read only. A stack that state still protects stays refused
// until it is migrated. State that exists but cannot be read stops startup.
func (s *Server) openSecretSources() (*legacybroker.State, *legacybroker.Records, error) {
	providers, err := secretproviders.Open(s.cfg.SecretProviders)
	if err != nil {
		return nil, nil, err
	}
	if providers != nil {
		s.secrets.Providers = providers
	}
	records := legacybroker.Open(s.cfg.DataDir)
	state, err := legacybroker.OpenState(s.cfg.DataDir, records)
	if err != nil {
		return nil, nil, err
	}
	if state != nil {
		s.secrets.Protected = state.Protected
	}
	return state, records, nil
}

// rewriteSecrets restores managed files Brine has written for local stacks,
// which a reboot clears. It only writes files and never starts containers.
// Brine's own agent may still be opening Dill's host package, so a stack that
// fails is tried again a few times.
func (s *Server) rewriteSecrets(ctx context.Context) {
	names, err := s.secrets.Store.Stacks()
	if err != nil {
		log.Printf("secrets: bindings unavailable; no files rewritten")
		return
	}
	var pending []string
	for _, name := range names {
		stack, err := s.store.Get(name)
		// A stack that deploys to a host has nothing to rewrite here.
		if err != nil || stack.RemoteGit != nil || stack.Host != "" {
			continue
		}
		if written, err := s.secrets.Store.Written(name, secretfiles.LocalTarget); err != nil || len(written) > 0 {
			pending = append(pending, name)
		}
	}
	rewritten, refused := 0, 0
	for attempt := 0; attempt < 5 && len(pending) > 0; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		var failed []string
		for _, name := range pending {
			if ctx.Err() != nil {
				return
			}
			rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err := s.web.RewriteSecrets(rctx, name)
			cancel()
			switch {
			case errors.Is(err, hostdeploy.ErrLegacySecret), errors.Is(err, hostdeploy.ErrQuarantined), errors.Is(err, hostdeploy.ErrNoQuarantine), errors.Is(err, hostdeploy.ErrBroker), errors.Is(err, hostdeploy.ErrNotDeployable):
				// Refused, not busy: another attempt is refused too.
				log.Printf("secrets: %s: managed files not rewritten: %v", name, err)
				refused++
			case err != nil:
				failed = append(failed, name)
			default:
				rewritten++
			}
		}
		pending = failed
	}
	if rewritten+refused+len(pending) > 0 {
		log.Printf("secrets: rewrote managed files for %d stacks; %d failed", rewritten, refused+len(pending))
	}
}
