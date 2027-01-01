package server

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/store"
)

// openSecretSources opens the providers that managed secret bindings use. The files
// are written by the stack's host, Brine's own agent for a stack on this machine.
// The owner's saved connections come with them, so the Settings page can add one
// also where Brine was started without --secret-providers.
func (s *Server) openSecretSources() error {
	providers, err := secretproviders.OpenService(s.Config.SecretProviders, s.Config.DataDir)
	if err != nil {
		return err
	}
	s.secrets.SetProviders(providers)
	return nil
}

// rewriteSecrets restores managed files Brine has written for local stacks,
// which a reboot clears where --secrets-dir is in memory. It only writes files
// and never starts containers.
// Brine's own agent may still be opening Dill's host package, so a stack that
// fails is tried again a few times.
func (s *Server) rewriteSecrets(ctx context.Context) {
	names, err := s.secrets.Store.Stacks()
	if err != nil {
		log.Printf("secrets: bindings unavailable; no files rewritten")
		return
	}
	var pending []store.StackID
	for _, name := range names {
		stack, err := s.Stacks.Get(name)
		// A stack that deploys to a host has nothing to rewrite here.
		if err != nil || stack.Host != "" {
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
		var failed []store.StackID
		for _, name := range pending {
			if ctx.Err() != nil {
				return
			}
			rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err := s.deploys.RewriteSecrets(rctx, name)
			cancel()
			switch {
			case errors.Is(err, hostdeploy.ErrNotDeployable), errors.Is(err, secretfiles.ErrRetype):
				// Refused, not busy: another attempt is refused too.
				log.Printf("secrets: %s: managed files not rewritten: %v", s.Stacks.Label(name), err)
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
