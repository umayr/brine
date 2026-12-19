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
	"github.com/umayr/brine/internal/localattempts"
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

type activityLedger struct {
	a   *activityFixture
	now time.Time
}

func (a *activityFixture) ledger(now time.Time) activityLedger { return activityLedger{a, now} }

// ListAll serves the whole ledger with one call, as the real store does.
func (l activityLedger) ListAll() ([]localattempts.Record, error) {
	registered := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	var out []localattempts.Record
	for _, stack := range []string{"observability", "media", "homepage"} {
		rows, err := l.List(stack, registered)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func (l activityLedger) List(stack string, registeredAt time.Time) ([]localattempts.Record, error) {
	if l.a.mode == "unreadable" {
		return nil, localattempts.ErrUnavailable
	}
	rec := func(action string, state localattempts.State, actor string, ago time.Duration, rev string) localattempts.Record {
		started := l.now.Add(-ago)
		r := localattempts.Record{
			ID:    fmt.Sprintf("%032x", started.UnixNano()+int64(len(stack))),
			Input: localattempts.Input{Stack: stack, Actor: actor, Source: "workspace", Action: action, TargetDigest: hexRun("a", 64), SourceRevision: rev, RegisteredAt: registeredAt, SourceUpdatedAt: registeredAt},
			State: state, StartedAt: started,
		}
		if state != localattempts.Pending {
			r.FinishedAt = started.Add(4 * time.Second)
		}
		return r
	}
	ok, bad, unknown, pending := localattempts.ReturnedOK, localattempts.ReturnedError, localattempts.Unknown, localattempts.Pending
	var out []localattempts.Record
	switch stack {
	case "observability":
		out = []localattempts.Record{
			rec("deploy", ok, "admin", 3*time.Hour, hexRun("7", 64)),
			rec("restart", ok, "admin", 26*time.Hour, ""),
			rec("down", bad, "admin", 50*time.Hour, ""),
		}
		for i := 0; i < 60; i++ { // enough older records to need a second page
			out = append(out, rec("restart", ok, "admin", time.Duration(60+i)*time.Hour, ""))
		}
	case "media":
		out = []localattempts.Record{
			rec("deploy", unknown, "admin", 40*time.Minute, ""),
			rec("start", pending, "admin", 20*time.Second, ""),
			rec("deploy", pending, "admin", 2*time.Hour, ""), // started long ago, no outcome
		}
	case "homepage":
		out = []localattempts.Record{
			rec("stop", ok, "webhook", 5*time.Hour, ""),
			rec("deploy", bad, "admin", 30*time.Minute, hexRun("5", 64)),
			rec("teardown", ok, "admin", 90*time.Hour, ""),
		}
	}
	// Newest first, as the real ledger lists.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].StartedAt.After(out[i].StartedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

// enableDeploys keeps two deploy records of Brine's own agent for edge-docs in a
// real deploy record store under dir: a webhook's up that succeeded and a down
// that failed. Nothing deploys them; the store is only read. In unreadable mode
// a damaged record makes the whole source unavailable.
func (a *activityFixture) enableDeploys(h *web.Handler, dir string) error {
	st := hostdeploy.NewStore(filepath.Join(dir, "host-deploys"))
	now := time.Now().UTC()
	for i, r := range []struct {
		action, outcome, actor, reason string
		ago                            time.Duration
	}{
		{hostdeploy.ActionUp, hostdeploy.OutcomeSucceeded, "webhook: nightly", "", 10 * time.Minute},
		{hostdeploy.ActionDown, hostdeploy.OutcomeFailed, "admin", "the engine did not stop edge-docs-web-1 in time", 70 * time.Minute},
	} {
		sent := now.Add(-r.ago)
		rec := &hostdeploy.Record{
			Version: 1, RequestID: fmt.Sprintf("%032x", 0xd0+i), Stack: "edge-docs", Host: hostdeploy.LocalHost, Actor: r.actor,
			Action: r.action, CreatedAt: sent.Add(-time.Minute), SentAt: &sent, Source: "workspace",
			State: hostdeploy.StateRecorded, Outcome: r.outcome, Reason: r.reason,
		}
		if err := st.Save(rec); err != nil {
			return err
		}
	}
	if a.mode == "unreadable" {
		if err := os.WriteFile(filepath.Join(dir, "host-deploys", "edge-docs", hexRun("f", 32)+".json"), []byte("{"), 0o600); err != nil {
			return err
		}
	}
	h.EnableHostDeploys(hostdeploy.New(nil, st, nil))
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
