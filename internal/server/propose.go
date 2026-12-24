package server

import (
	"context"
	"log"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/store"
)

// mountAgents adds what agents may do: the REST routes and the MCP server, which
// is off until an owner switches it on in Settings.
func (s *Server) mountAgents(r chi.Router) {
	service := &agents.Service{Stacks: s.store, Drafts: drafts.Open(s.cfg.DataDir)}
	if s.agent != nil {
		if service.Dill = s.agent.Dill(); service.Dill != nil {
			service.CheckDraft = service.Dill.CheckDraft
		}
	}
	s.agents = &agents.Server{Service: service, Settings: agents.SettingsStore{Dir: s.cfg.DataDir}, Address: publicOrigin(s.cfg.OIDC.PublicURL), Version: func() string { return s.Version }}
	s.web.EnableAgents(s.agents)
	s.agents.Mount(r)
	// Webhooks add to this once they are on; see configureWebhooks.
	s.mount.OnStackDeleted(func(ctx context.Context, st *store.Stack) error { s.forgetDrafts(ctx, st); return nil })
}

// forgetDrafts removes a deleted stack's drafts. One that stays can only be
// discarded: it names a stack that is gone, also once there is another of the
// same name.
func (s *Server) forgetDrafts(_ context.Context, st *store.Stack) {
	if err := s.agents.Drafts.Forget(st.Name); err != nil {
		log.Printf("stack %s was deleted, but not all of its drafts; discard them under Attention", st.Name)
	}
}

// publicOrigin is --public-url as an origin, or empty.
func publicOrigin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
