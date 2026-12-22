package server

import (
	"context"
	"log"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// webhookDeployJournal journals a deploy sent to an agent from the API, the UI
// or Git auto-deploy as an operation, the way a triggered one is: accepted and
// started when it is sent, then one terminal event with the outcome Dill
// reported. A triggered operation already has its own, so it is left alone.
// Every failure here is logged and changes nothing about the request.
type webhookDeployJournal struct{ s *Server }

func (j webhookDeployJournal) Begin(ctx context.Context, rec *hostdeploy.Record) func(*hostdeploy.Record) {
	s := j.s
	// Saved before the send, so that a restart finds the request's deploy.
	if id, ok := ctx.Value(webhookRequestKey{}).(string); ok && s.webhooks != nil {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		if s.webhooks.NoteDeploy(saveCtx, id, webhooks.DeployRef{Stack: rec.Stack, ID: rec.RequestID}) != nil {
			log.Print("webhooks: a request's deploy could not be noted; after a restart its outcome reads as unknown")
		}
		cancel()
	}
	if ctx.Value(webhookObservedOperationKey{}) != nil || s.webhooks == nil || s.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	st, e := s.store.Get(rec.Stack)
	if e != nil {
		return nil
	}
	sid := webhookStackID(st)
	if sid == "" {
		return nil
	}
	var target webhooks.Resource
	if rec.Host == hostdeploy.LocalHost {
		id := (&webhookDispatcher{s: s}).localTargetID()
		if id == "" {
			return nil
		}
		target = webhooks.Resource{ID: id, Kind: "local"}
	} else {
		target = webhooks.Resource{ID: hostTargetID(rec.Host), Name: s.web.HostName(rec.Host), Kind: "host"}
	}
	source := rec.Source
	if source == "" {
		source = "unknown"
	}
	// A go back deploys an earlier revision, which the event names.
	earlier := ""
	if rec.GoBack != "" {
		earlier = rec.Revision
	}
	op, e := s.webhooks.BeginSentOperation(ctx, webhooks.Event{ID: webhooks.NewOperationID(), Stack: webhooks.Resource{ID: sid, Name: st.Name, Kind: "stack"}, Source: webhooks.Resource{Kind: source, Name: earlier}, Target: target, Action: webhookOperationAction(rec.ActionName())})
	if e != nil {
		log.Print("Operation journal unavailable; the deploy was not journaled")
		return nil
	}
	return func(final *hostdeploy.Record) {
		// The outcome is what Dill reported, and unknown unless Dill gave a final
		// answer. A later answer does not change a journaled unknown, as for a
		// triggered operation.
		saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		kind, outcome, effects, reason := hostOutcome(hostdeploy.AutomateResult{Record: final})
		op.Report(eventSnapshots(final))
		if op.Finish(saveCtx, kind, outcome, effects, reason) != nil {
			log.Print("Operation journal could not record the outcome of a deploy; inspect the stack's History before retrying")
		}
	}
}

// webhookOperationAction names an operation in the trigger actions' words. Any
// other action keeps its recorded name, so a new action needs no change here.
func webhookOperationAction(action string) string {
	if action == hostdeploy.ActionUp {
		return "deploy"
	}
	return action
}
