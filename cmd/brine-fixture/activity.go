package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Synthetic records for every Activity source and outcome. Nothing here reads or
// writes a real ledger; the attempt ledger and request ledger are served from
// memory, and the webhook requests go through the real webhook store with a
// dispatcher that only returns scripted results.
var activityStacks = []string{"edge-sync", "edge-docs", "edge-blog"}

type activityFixture struct{ mode string }

func newActivityFixture(mode string) *activityFixture { return &activityFixture{mode: mode} }

func hexRun(c string, n int) string { return strings.Repeat(c, n) }

// intents is the remote request ledger. Remote requests keep no time.
func (a *activityFixture) intents() ([]store.ManualDeploymentIntent, error) {
	if a.mode == "unreadable" {
		return nil, store.ErrManualIntent
	}
	target := hexRun("a", 64)
	sel := "sha256:" + hexRun("b", 64)
	return []store.ManualDeploymentIntent{
		{Host: "alpha-box", Target: target, Stack: "media", Mode: "create", Request: hexRun("1", 32), Journal: hexRun("2", 32), Selection: sel, Stage: hexRun("3", 32), Manifest: hexRun("4", 64), Resolved: true},
		{Host: "alpha-box", Target: target, Stack: "observability", Mode: "stop", Request: hexRun("5", 32), PriorRequest: hexRun("6", 32), Journal: hexRun("7", 32), Selection: sel, Resolved: true},
		{Host: "alpha-box", Target: target, Stack: "homepage", Mode: "update", Request: hexRun("8", 32), PriorRequest: hexRun("9", 32), Journal: hexRun("c", 32), Selection: sel, Stage: hexRun("d", 32), Manifest: hexRun("e", 64)},
	}, nil
}

// policy attaches the Git auto-deploy record to the synthetic edge stacks.
func (a *activityFixture) policy(st *store.Stack) *store.Stack {
	if a == nil {
		return st
	}
	base := store.RemoteGitPolicy{Host: "alpha-box", Target: hexRun("a", 64), Source: hexRun("f", 64), Enabled: true}
	switch st.Name {
	case "edge-sync":
		p := base
		p.Commit, p.Seen, p.Request, p.Journal, p.Phase, p.Reason = hexRun("1a", 20), hexRun("1a", 20), hexRun("a1", 16), hexRun("b1", 16), "pending", "unknown"
		st.RemoteGit = &p
	case "edge-docs":
		p := base
		p.Commit, p.Seen, p.Phase, p.Reason, p.Enabled = hexRun("2b", 20), hexRun("2b", 20), "blocked", "not-admitted", false
		st.RemoteGit = &p
	case "edge-blog":
		p := base
		p.Commit, p.Seen, p.Phase = hexRun("3c", 20), hexRun("3c", 20), "succeeded"
		st.RemoteGit = &p
	}
	return st
}

// seedDeploys keeps the deploy records of Brine's own agent in the real record
// store the stack pages read: two for edge-docs (a webhook's up that succeeded
// and a down that failed) and the history of the three base stacks, enough of it
// to need a second page. Nothing deploys them; the store is only read. Without a
// store (the agent is off) there is nothing to seed. In unreadable mode a damaged
// record makes the whole source unavailable.
func (a *activityFixture) seedDeploys(st *hostdeploy.Store, dir string) error {
	if st == nil {
		return nil
	}
	now := time.Now().UTC()
	n := 0
	save := func(stack, action, outcome, actor, reason string, ago time.Duration) error {
		n++
		sent := now.Add(-ago)
		rec := &hostdeploy.Record{
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xd0+n), Stack: stack, Host: hostdeploy.LocalHost, Actor: actor,
			Action: action, CreatedAt: sent.Add(-time.Minute), SentAt: &sent, Source: "workspace",
			State: hostdeploy.StateRecorded, Outcome: outcome, Reason: reason,
		}
		if outcome == hostdeploy.OutcomeRunning {
			rec.State = hostdeploy.StateSending
		}
		if outcome == hostdeploy.OutcomeSucceeded && action == hostdeploy.ActionUp {
			rec.Revision = hexRun("7", 64)
		}
		if stack == "homepage" && action == hostdeploy.ActionUp {
			rec.Revision = hexRun("5", 64)
		}
		return st.Save(rec)
	}
	type row struct {
		stack, action, outcome, actor, reason string
		ago                                   time.Duration
	}
	rows := []row{
		{"edge-docs", hostdeploy.ActionUp, hostdeploy.OutcomeSucceeded, "webhook: nightly", "", 10 * time.Minute},
		{"edge-docs", hostdeploy.ActionDown, hostdeploy.OutcomeFailed, "admin", "the engine did not stop edge-docs-web-1 in time", 70 * time.Minute},
		{"observability", hostdeploy.ActionUp, hostdeploy.OutcomeSucceeded, "admin", "", 3 * time.Hour},
		{"observability", hostdeploy.ActionRestart, hostdeploy.OutcomeSucceeded, "admin", "", 26 * time.Hour},
		{"observability", hostdeploy.ActionDown, hostdeploy.OutcomeFailed, "admin", "", 50 * time.Hour},
		{"media", hostdeploy.ActionUp, hostdeploy.OutcomeUnknown, "admin", "", 40 * time.Minute},
		{"media", hostdeploy.ActionStart, hostdeploy.OutcomeRunning, "admin", "", 20 * time.Second},
		{"media", hostdeploy.ActionUp, hostdeploy.OutcomeRunning, "admin", "", 2 * time.Hour}, // sent long ago, no outcome
		{"homepage", hostdeploy.ActionStop, hostdeploy.OutcomeSucceeded, "admin", "", 5 * time.Hour},
		{"homepage", hostdeploy.ActionUp, hostdeploy.OutcomeFailed, "admin", "", 30 * time.Minute},
		{"homepage", hostdeploy.ActionTeardown, hostdeploy.OutcomeSucceeded, "admin", "", 90 * time.Hour},
	}
	for i := 0; i < 60; i++ { // enough older records to need a second page
		rows = append(rows, row{"observability", hostdeploy.ActionRestart, hostdeploy.OutcomeSucceeded, "admin", "", time.Duration(60+i) * time.Hour})
	}
	for _, r := range rows {
		if err := save(r.stack, r.action, r.outcome, r.actor, r.reason, r.ago); err != nil {
			return err
		}
	}
	if a.mode == "unreadable" {
		if err := os.WriteFile(filepath.Join(dir, "host-deploys", "edge-docs", hexRun("f", 32)+".json"), []byte("{"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// scriptedHooks answers every accepted webhook request with a fixed result.
type scriptedHooks struct {
	stacks map[string]string
}

func (scriptedHooks) Validate(context.Context, webhooks.Trigger) error { return nil }
func (h scriptedHooks) Execute(ctx context.Context, t webhooks.Trigger, r webhooks.IncomingRequest) webhooks.TriggerResult {
	switch h.stacks[t.StackID] + "/" + t.Action {
	case "media/deploy":
		return webhooks.TriggerResult{Status: "completed", Outcome: "success", OperationID: r.ID}
	case "homepage/restart":
		return webhooks.TriggerResult{Status: "completed", Outcome: "failure", Reason: "execution_failed", OperationID: r.ID}
	case "observability/plan":
		return webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied", OperationID: r.ID}
	case "edge-sync/stop":
		return webhooks.TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "execution_unconfirmed", OperationID: r.ID}
	case "edge-docs/start":
		<-ctx.Done() // still running
		return webhooks.TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "execution_unconfirmed", OperationID: r.ID}
	}
	return webhooks.TriggerResult{Status: "rejected", Reason: "admission_denied", OperationID: r.ID}
}
func (h scriptedHooks) WebhookOptions(context.Context) ([]web.WebhookOption, error) {
	return []web.WebhookOption{}, nil
}
func (h scriptedHooks) ActivityNames() (map[string]string, string, error) {
	return h.stacks, "hook_local", nil
}

// enableWebhooks opens a real webhook store, signs and accepts a few synthetic
// requests and runs the worker with the scripted dispatcher above.
func (a *activityFixture) enableWebhooks(h *web.Handler, dir string) (func(), error) {
	svc, err := webhooks.Open(webhooks.Config{Directory: filepath.Join(dir, "webhooks"), EncryptionKey: bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, n := range append([]string{"observability", "media", "homepage"}, activityStacks...) {
		names["hook_"+n] = n
	}
	disp := scriptedHooks{stacks: names}
	h.EnableWebhooks(svc, disp)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.RunTriggers(ctx, disp) }()
	stop := func() { cancel(); <-done; _ = svc.Close() }
	steps := []struct{ stack, action, want string }{
		{"media", "deploy", "completed"}, {"homepage", "restart", "completed"}, {"observability", "plan", "rejected"},
		{"edge-sync", "stop", "unknown"}, {"edge-docs", "start", "running"},
	}
	for i, step := range steps {
		trigger, secret, err := svc.SaveTrigger(ctx, webhooks.Trigger{Name: "synthetic " + step.action, StackID: "hook_" + step.stack, TargetID: "hook_local", Action: step.action, Enabled: true, RequestsPerMinute: 60})
		if err != nil {
			stop()
			return nil, err
		}
		body := []byte(fmt.Sprintf(`{"id":"synthetic-%d"}`, i))
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		if _, err := svc.Accept(ctx, trigger.ID, ts, webhooks.Sign([]byte(secret), ts, body), body, disp); err != nil {
			stop()
			return nil, err
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			reqs, err := svc.Requests(ctx, trigger.ID)
			if err == nil && len(reqs) == 1 && reqs[0].Status == step.want {
				break
			}
			if time.Now().After(deadline) {
				stop()
				return nil, errors.New("synthetic webhook request did not reach " + step.want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return stop, nil
}
