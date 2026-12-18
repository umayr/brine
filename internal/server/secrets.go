package server

import (
	"context"
	"log"
	"time"

	"github.com/umayr/brine/internal/brokerapp"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/secretfiles"
)

// installSecrets wires managed secret bindings into local operations. Provider
// access and broker protection are added by Run.
func (s *Server) installSecrets() {
	s.secrets = secretfiles.NewManager(secretfiles.NewStore(s.cfg.DataDir, s.store))
	if s.agent == nil || s.agent.Dill() == nil {
		return
	}
	runner := s.agent.Dill()
	dir := s.cfg.SecretsDir
	if dir == "" {
		dir = secretfiles.DefaultDir
	}
	runner.SecretsDir = dir
	s.localSecrets = secretfiles.Local{Runner: runner, Dir: dir}
	runner.ExplainSecrets = func(ctx context.Context, path string) string {
		if runner.ResolveStack == nil {
			return ""
		}
		name, err := runner.ResolveStack(path)
		if err != nil || name == "" {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return s.localSecrets.Problems(ctx, name, path)
	}
	runner.PrepareSecrets = func(ctx context.Context, path string) error {
		// Without an identity the bindings are unknown, so nothing may start.
		if runner.ResolveStack == nil {
			return secretfiles.IdentityError()
		}
		name, err := runner.ResolveStack(path)
		if err != nil || name == "" {
			return secretfiles.IdentityError()
		}
		return s.secrets.PrepareLocal(ctx, s.localSecrets, name, path)
	}
}

// openSecretSources opens the broker and the providers managed bindings use.
// A policy without registrations needs no broker state.
func (s *Server) openSecretSources() (*brokerapp.Service, error) {
	providers, err := brokerapp.OpenProviders(s.cfg.DataDir, s.cfg.BrokerPolicy)
	if err != nil {
		return nil, brokerapp.ErrUnavailable
	}
	if providers != nil {
		s.secrets.Providers = providers
		return nil, nil
	}
	broker, err := brokerapp.Open(s.cfg.DataDir, s.cfg.BrokerPolicy)
	if err != nil {
		return nil, brokerapp.ErrUnavailable
	}
	if broker != nil {
		if broker.Enabled() {
			s.secrets.Providers = broker
		}
		s.secrets.Protected = func(stack string) (bool, error) {
			protected, err := broker.Protected(stack)
			return protected || len(broker.Scopes(stack)) > 0, err
		}
	}
	return broker, nil
}

// rewriteSecrets restores managed files Brine has written for local stacks,
// which a reboot clears. It only writes files and never starts containers.
func (s *Server) rewriteSecrets(ctx context.Context) {
	runner := s.agent.Dill()
	names, err := s.secrets.Store.Stacks()
	if err != nil {
		log.Printf("secrets: bindings unavailable; no files rewritten")
		return
	}
	rewritten, failed := 0, 0
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		stack, err := s.store.Get(name)
		// A stack that deploys to a host has nothing to rewrite here.
		if err != nil || stack.RemoteGit != nil || stack.Host != "" {
			continue
		}
		written, err := s.secrets.Store.Written(name, secretfiles.LocalTarget)
		if err != nil {
			failed++
			continue
		}
		if len(written) == 0 {
			continue
		}
		if s.rewriteStack(ctx, runner, name, stack.PklPath) != nil {
			failed++
		} else {
			rewritten++
		}
	}
	if rewritten+failed > 0 {
		log.Printf("secrets: rewrote managed files for %d stacks; %d failed", rewritten, failed)
	}
}

func (s *Server) rewriteStack(ctx context.Context, runner *dill.Runner, name, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	unlock, err := runner.LockStackContext(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	if runner.CheckSource != nil {
		if err := runner.CheckSource(path); err != nil {
			return err
		}
	}
	// The same gate as an ordinary lifecycle action: a protected stack is never
	// written.
	if runner.BeforeLegacyAction != nil {
		if err := runner.BeforeLegacyAction(ctx, path); err != nil {
			return err
		}
	}
	return s.secrets.PrepareLocal(ctx, s.localSecrets, name, path)
}
