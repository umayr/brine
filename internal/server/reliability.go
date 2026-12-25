package server

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// startKeeper has the samples of containers looked after. A stopping Brine
// waits for what it started.
func (s *Server) startKeeper(ctx context.Context) {
	if s.deploys == nil {
		return
	}
	k := newKeeper(ctx, keeperOf{s})
	s.keeper = k
	s.web.EnableReliability(func(st *store.Stack) ([]string, time.Time) {
		return k.waiting(s.keptTarget(st), webhookStackID(st))
	})
	done := make(chan struct{})
	s.stopping = append(s.stopping, stoppingWorker{"a start or restart by Brine itself", done})
	go func() {
		defer close(done)
		k.wait()
	}()
}

// keptTarget is the target ID a stack's samples have.
func (s *Server) keptTarget(st *store.Stack) string {
	if st.Host == "" {
		return (&webhookDispatcher{s: s}).localTargetID()
	}
	return hostTargetID(st.Host)
}

// keptSamples is what one sample says of the stacks that may need Brine.
func (s *Server) keptSamples(target webhooks.Resource, stacks map[string]*store.Stack, containers map[string][]engine.ContainerInfo, health map[string][]webhooks.Observation) []keptSample {
	var out []keptSample
	for name, list := range containers {
		st := stacks[name]
		sample := keptSample{stack: st, res: webhooks.Resource{ID: webhookStackID(st), Name: name, Kind: "stack"}, target: target}
		sample.ready = true
		for i, c := range list {
			service, _, _, running, ok := web.AppContainer(c, name, false)
			if !ok {
				continue
			}
			if h := health[name][i]; c.State != "running" || h.Availability == "unavailable" || h.Value != nil && *h.Value != "healthy" && *h.Value != "none" && *h.Value != "" {
				sample.ready = false
			}
			switch h := health[name][i]; {
			case c.State == "running" && h.Availability == "unavailable":
				sample.unknown = true
			case c.State == "running" && h.Value != nil && *h.Value == "unhealthy":
				sample.unhealthy = append(sample.unhealthy, service)
			}
			switch {
			case !c.HoldsStorage:
			case c.State == "exited" || c.State == "created" || c.State == "dead":
				sample.down = append(sample.down, service)
			case running || c.State == "running":
				sample.up = append(sample.up, service)
			}
		}
		slices.Sort(sample.down)
		slices.Sort(sample.up)
		sample.held = func() bool {
			return s.deploys.Requests.Occupied(st.Name, st.CreatedAt) || s.deploys.Requests.NotMoving(context.Background(), st.Name) != nil
		}
		out = append(out, sample)
	}
	return out
}

type keeperOf struct{ s *Server }

func (w keeperOf) Before(stackID string) ([]string, error) {
	if w.s.web.Groups() == nil {
		return nil, nil
	}
	return w.s.web.Groups().Before(stackID)
}

func (w keeperOf) Settings(ctx context.Context, stackID string) (webhooks.Reliability, error) {
	all, err := w.s.webhooks.Reliability(ctx)
	if err != nil {
		return all, err
	}
	own, err := w.s.webhooks.StackReliability(ctx, stackID)
	return all.Over(own), err
}

func (w keeperOf) Kept(ctx context.Context, stackID, targetID string) (webhooks.KeptApp, error) {
	return w.s.webhooks.KeptApp(ctx, stackID, targetID)
}

func (w keeperOf) Keep(ctx context.Context, stack, target webhooks.Resource, k webhooks.KeptApp, told, reason string, services []string) error {
	return w.s.webhooks.KeepApp(ctx, stack, target, k, told, reason, services)
}

func (w keeperOf) Storage(ctx context.Context, st *store.Stack) (*agentapi.CheckStorageResponse, error) {
	return w.s.web.CheckStorage(ctx, st)
}

func (w keeperOf) May(ctx context.Context, st *store.Stack) (time.Time, error) {
	return w.s.web.MayKeep(ctx, st)
}

// Request records what Brine sends by itself in the audit log, as a person's
// own start or restart would be.
func (w keeperOf) Request(ctx context.Context, st *store.Stack, action hostdeploy.Action, services []string) error {
	host := st.Host
	if host == "" {
		host = audit.LocalHost
	}
	name := map[hostdeploy.Action]string{hostdeploy.ActionStart: "stack.start", hostdeploy.ActionRestart: "stack.restart"}[action]
	e := audit.Entry{Time: time.Now(), Actor: "brine", Action: name, Object: st.Name, Stack: st.Name, Host: host, Result: audit.ResultStarted, Op: audit.NewOp()}
	record := func() {
		if w.s.audit != nil {
			w.s.audit.Record(e)
		}
	}
	record()
	err := w.s.web.Keep(ctx, st.Name, action, services)
	e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
	if err != nil {
		e.Result, e.Status = audit.ResultInvalid, http.StatusConflict
	}
	record()
	return err
}
