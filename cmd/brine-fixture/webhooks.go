package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Only the explicit synthetic fixture creates a known non-secret key. Production
// startup must require an independently provisioned encryption key instead.
func fixtureWebhooks(dir string) (*webhooks.Service, error) {
	return webhooks.Open(webhooks.Config{Directory: filepath.Join(dir, "webhooks"), EncryptionKey: bytes.Repeat([]byte{7}, 32)})
}

type fixtureHookDispatcher struct{ stacks *store.FSStore }

// ActivityNames names the stacks that records and schedules are about.
func (d fixtureHookDispatcher) ActivityNames() (map[string]string, string, error) {
	st, err := d.stacks.Find("", "homepage")
	if err != nil {
		return nil, "", err
	}
	// The options bind "fixture-homepage", so it names the stack too.
	return map[string]string{webhooks.StackID(st.ID, st.CreatedAt): "local/" + st.Name, "fixture-homepage": "local/" + st.Name}, "fixture-local", nil
}

func (fixtureHookDispatcher) BackupTargetID(*store.Stack) string { return "fixture-local" }

func (fixtureHookDispatcher) Validate(_ context.Context, t webhooks.Trigger) error {
	// A backup or job schedule and a rule for updates may be saved; nothing
	// runs them.
	if t.Action == webhooks.ActionBackup || t.Action == webhooks.ActionJob || t.Action == webhooks.ActionAutoUpdate {
		return nil
	}
	if t.StackID != "fixture-homepage" || t.TargetID != "fixture-local" || !containsFixtureAction(t.Action) {
		return webhooks.ErrUnsupported
	}
	return nil
}
func containsFixtureAction(a string) bool {
	return slices.Contains(webhooks.Actions, a)
}
func (fixtureHookDispatcher) Execute(context.Context, webhooks.Trigger, webhooks.IncomingRequest) webhooks.TriggerResult {
	return webhooks.TriggerResult{Status: "rejected", Reason: "synthetic_fixture_never_executes"}
}
func (fixtureHookDispatcher) WebhookOptions(context.Context) ([]web.WebhookOption, error) {
	return []web.WebhookOption{{StackID: "fixture-homepage", StackName: "homepage", TargetID: "fixture-local", TargetName: "Local (synthetic)", Actions: webhooks.Actions}}, nil
}
