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
	"github.com/umayr/brine/internal/store"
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.WebhooksEnabled && webhookIngressPath(r) {
			if s.webhooks == nil {
				http.Error(w, "Webhook service unavailable", 503)
				return
			}
			s.webhooks.Ingress(s.webhookDispatcher).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) prepareWebhooks(ctx context.Context) error {
	if !s.cfg.WebhooksEnabled {
		return nil
	}
	if s.authn == nil || !s.authn.Enabled() {
		return errors.New("webhooks require authentication")
	}
	dir := s.cfg.WebhooksDir()
	if e := webhooks.Provision(dir); e != nil {
		return errors.New("webhook storage cannot be created in the data directory")
	}
	key, e := webhooks.LoadKey(filepath.Join(dir, webhooks.KeyFile))
	if e != nil {
		return fmt.Errorf("%s: %w. %s", filepath.Join(dir, webhooks.KeyFile), e, config.StateAdvice)
	}
	defer clear(key)
	observed, ok := s.store.(metadataStore)
	if !ok {
		return errors.New("webhook source observation requires an authoritative metadata store")
	}
	cfg := webhooks.Config{Directory: dir, EncryptionKey: key, AllowPrivateCIDRs: s.cfg.WebhooksAllowPrivateCIDRs, MaxPending: s.cfg.WebhooksMaxPending, Retention: s.cfg.WebhooksRetention, RunTimeout: s.cfg.DeployTimeout,
		ObserveMetadata: observeMetadata(observed), NameAlert: s.alertName}
	if s.agent != nil && s.agent.Engine() != nil && (&webhookDispatcher{s: s}).localTargetID() != "" {
		cfg.Sample = s.sampleLocalRuntime
	}
	if s.web.Groups() != nil {
		cfg.GroupStacks = s.web.Groups().Identities
	}
	svc, e := webhooks.OpenExisting(cfg)
	if e != nil {
		return fmt.Errorf("%s cannot be used: it is damaged, others may change it, or a newer Brine wrote it. %s", filepath.Join(dir, "webhooks.db"), config.StateAdvice)
	}
	if e = journalMetadata(ctx, observed, svc); e != nil {
		svc.Close()
		return e
	}
	s.webhooks = svc
	if s.webhookDispatcher == nil {
		s.webhookDispatcher = &webhookDispatcher{s: s}
	}
	s.configureWebhookProducers()
	s.startKeeper(ctx)
	s.web.EnableWebhooks(svc, s.webhookDispatcher)
	if s.mount != nil {
		s.mount.OnStackDeleted(func(ctx context.Context, st *store.Stack) error {
			s.forgetStack(ctx, st)
			return svc.DeleteStackTriggers(ctx, webhookStackID(st))
		})
	}
	go func() {
		if e := svc.Run(ctx); e != nil {
			log.Print("webhook delivery worker stopped; inspect webhook storage before retrying delivery")
		}
	}()
	if s.webhookDispatcher != nil {
		s.startTriggerWorker(ctx, svc)
	}
	return nil
}

// startTriggerWorker runs the webhook trigger worker until ctx ends. A stopping
// Brine waits for it after the drain, so the request it is running records
// how its deploy ended.
func (s *Server) startTriggerWorker(ctx context.Context, svc *webhooks.Service) {
	done := make(chan struct{})
	s.stopping = append(s.stopping, stoppingWorker{"the webhook trigger worker", done})
	go func() {
		defer close(done)
		if e := svc.RunTriggers(ctx, s.webhookDispatcher); e != nil {
			log.Print("webhook trigger worker stopped; inspect request records and targets; do not retry uncertain operations")
		}
	}()
}
