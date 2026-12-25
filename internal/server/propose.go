package server

import (
	"context"
	"log"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// mountAgents adds what agents may do: the REST routes and the MCP server, which
// is off until an owner switches it on in Settings.
func (s *Server) mountAgents(r chi.Router) {
	service := &agents.Service{Stacks: s.store, Drafts: drafts.Open(s.cfg.DataDir)}
	if s.agent != nil {
		service.Dill = s.agent.Dill()
	}
	if s.deploys != nil {
		service.Deploy, service.Host, service.Variables = func() *hostdeploy.Service { return s.deploys.Requests }, s.deploys.Host, s.deploys.Variables
	}
	s.agents = &agents.Server{Service: service, Settings: agents.SettingsStore{Dir: s.cfg.DataDir}, Address: publicOrigin(s.cfg.OIDC.PublicURL), Version: func() string { return s.cfg.Version }}
	s.web.EnableAgents(s.agents)
	s.web.EnableFiles(s.cfg.DataDir)
	s.agents.Mount(r)
	// Webhooks add to this once they are on; see configureWebhooks.
	s.mount.OnStackDeleted(func(ctx context.Context, st *store.Stack) error { s.forgetStack(ctx, st); return nil })
}

// forgetStack removes a deleted stack's drafts, and which app it was made from.
// A draft that stays can only be discarded: it names a stack that is gone, also
// once there is another of the same name. A later stack of the name is never taken
// for one made from the app.
func (s *Server) forgetStack(_ context.Context, st *store.Stack) {
	if s.catalogs != nil && s.catalogs.DropTie(st.Name) != nil {
		log.Printf("stack %s was deleted, but not the record of the app it was made from", st.Name)
	}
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
