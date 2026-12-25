package server

import (
	"context"
	"log"
	"net/url"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// openAgents is what agents may do: the REST routes and the MCP server, which is
// off until an owner switches it on in Settings.
func (s *Server) openAgents() *agents.Server {
	service := &agents.Service{Stacks: s.Stacks, Drafts: drafts.Open(s.Config.DataDir), Versions: s.versions, Dill: s.Agent.Dill(),
		Deploy: func() *hostdeploy.Service { return s.deploys.Requests }, Host: s.deploys.Host, Variables: s.deploys.Variables}
	return &agents.Server{Service: service, Settings: agents.SettingsStore{Dir: s.Config.DataDir}, Address: publicOrigin(s.Config.OIDC.PublicURL), Version: func() string { return s.Config.Version }}
}

// forgetStack removes a deleted stack's drafts and triggers, and which app it was
// made from.
// A draft that stays can only be discarded: it names a stack that is gone, also
// once there is another of the same name. A later stack of the name is never taken
// for one made from the app.
func (s *Server) forgetStack(ctx context.Context, st *store.Stack) error {
	if s.catalogs.DropTie(st.Name) != nil {
		log.Printf("stack %s was deleted, but not the record of the app it was made from", st.Name)
	}
	if err := s.agents.Drafts.Forget(st.Name); err != nil {
		log.Printf("stack %s was deleted, but not all of its drafts; discard them under Attention", st.Name)
	}
	if s.webhooks == nil {
		return nil
	}
	return s.webhooks.DeleteStackTriggers(ctx, webhookStackID(st))
}

// publicOrigin is --public-url as an origin, or empty.
func publicOrigin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
