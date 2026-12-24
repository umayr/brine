package main

import (
	"bytes"
	"context"
	"path/filepath"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Only the explicit synthetic fixture creates a known non-secret key. Production
// startup must require an independently provisioned encryption key instead.
func enableFixtureWebhooks(h *web.Handler, st store.StackStore, dir string) (*webhooks.Service, error) {
	s, e := webhooks.Open(webhooks.Config{Directory: filepath.Join(dir, "webhooks"), EncryptionKey: bytes.Repeat([]byte{7}, 32)})
	if e != nil {
		return nil, e
	}
	h.EnableWebhooks(s, fixtureHookDispatcher{st})
	return s, nil
}

type fixtureHookDispatcher struct{ stacks store.StackStore }

// ActivityNames names the stacks that records and schedules are about.
func (d fixtureHookDispatcher) ActivityNames() (map[string]string, string, error) {
	st, err := d.stacks.Get("homepage")
	if err != nil {
		return nil, "", err
	}
	// The options bind "fixture-homepage", so it names the stack too.
	return map[string]string{webhooks.StackID(st.Name, st.CreatedAt): st.Name, "fixture-homepage": st.Name}, "fixture-local", nil
}

func (fixtureHookDispatcher) BackupTargetID(*store.Stack) string { return "fixture-local" }

func (fixtureHookDispatcher) Validate(_ context.Context, t webhooks.Trigger) error {
	// A backup schedule and a rule for updates may be saved; nothing runs them.
	if t.Action == webhooks.ActionBackup || t.Action == webhooks.ActionAutoUpdate {
		return nil
	}
	if t.StackID != "fixture-homepage" || t.TargetID != "fixture-local" || !containsFixtureAction(t.Action) {
		return webhooks.ErrUnsupported
	}
	return nil
}
func containsFixtureAction(a string) bool {
	for _, v := range webhooks.Actions {
		if a == v {
			return true
		}
	}
	return false
}
func (fixtureHookDispatcher) Execute(context.Context, webhooks.Trigger, webhooks.IncomingRequest) webhooks.TriggerResult {
	return webhooks.TriggerResult{Status: "rejected", Reason: "synthetic_fixture_never_executes"}
}
func (fixtureHookDispatcher) WebhookOptions(context.Context) ([]web.WebhookOption, error) {
	return []web.WebhookOption{{StackID: "fixture-homepage", StackName: "homepage", TargetID: "fixture-local", TargetName: "Local (synthetic)", Actions: webhooks.Actions}}, nil
}
