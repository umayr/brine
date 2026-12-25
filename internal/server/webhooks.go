package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/webhooks"
)

// Only this exact HMAC-authenticated POST route is outside browser auth. Other
// paths/methods (including encoded/cleaned variants) keep ordinary auth+CSRF.
func webhookIngressPath(r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || !strings.HasPrefix(r.URL.Path, "/hooks/trg_") {
		return false
	}
	id := strings.TrimPrefix(r.URL.Path, "/hooks/trg_")
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (s *Server) withWebhookIngress(next http.Handler) http.Handler {
	if s.webhooks == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if webhookIngressPath(r) {
			s.webhooks.Ingress(s.webhookDispatcher).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// openWebhooks opens the webhooks, their alerts and what keeps apps running, where
// they are on.
func (s *Server) openWebhooks() error {
	if !s.Config.WebhooksEnabled {
		return nil
	}
	if !s.Auth.Enabled() {
		return errors.New("webhooks require authentication")
	}
	dir := s.Config.WebhooksDir()
	if e := webhooks.Provision(dir); e != nil {
		return errors.New("webhook storage cannot be created in the data directory")
	}
	key, e := webhooks.LoadKey(filepath.Join(dir, webhooks.KeyFile))
	if e != nil {
		return fmt.Errorf("%s: %w. %s", filepath.Join(dir, webhooks.KeyFile), e, config.StateAdvice)
	}
	defer clear(key)
	svc, e := webhooks.OpenExisting(webhooks.Config{Directory: dir, EncryptionKey: key, AllowPrivateCIDRs: s.Config.WebhooksAllowPrivateCIDRs, MaxPending: s.Config.WebhooksMaxPending, Retention: s.Config.WebhooksRetention, RunTimeout: s.Config.DeployTimeout})
	if e != nil {
		return fmt.Errorf("%s cannot be used: it is damaged, others may change it, or a newer Brine wrote it. %s", filepath.Join(dir, "webhooks.db"), config.StateAdvice)
	}
	s.webhooks = svc
	if e = s.configureWebhookMetadata(s.workers.ctx, svc); e != nil {
		return e
	}
	svc.SetGroups(s.groups.Identities)
	svc.ConfigureAlerts(s.alertName)
	d := &webhookDispatcher{s: s}
	s.webhookDispatcher = d
	s.observePulls()
	s.keeper = newKeeper(s.workers.ctx, keeperOf{s})
	if d.localTargetID() == "" {
		return nil
	}
	return svc.ConfigureSampling(s.sampleLocalRuntime)
}

// workWebhooks starts what the webhooks do by themselves.
func (s *Server) workWebhooks() {
	s.workers.start("a start or restart by Brine itself", func(context.Context) { s.keeper.wait() })
	s.workers.start("the sending of webhooks", func(ctx context.Context) {
		if e := s.webhooks.Run(ctx); e != nil {
			log.Print("webhook delivery worker stopped; inspect webhook storage before retrying delivery")
		}
	})
	s.workers.start("the webhook trigger worker", func(ctx context.Context) {
		if e := s.webhooks.RunTriggers(ctx, s.webhookDispatcher); e != nil {
			log.Print("webhook trigger worker stopped; inspect request records and targets; do not retry uncertain operations")
		}
	})
	s.workers.start("the update rules of groups", s.syncGroupRules)
}
