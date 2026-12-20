package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/umayr/brine/internal/oldtargets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// lastHTTPSRelease is the last release that could resolve an HTTPS request.
const lastHTTPSRelease = "v0.15.0"

// manualLedger reads the HTTPS requests an earlier release recorded.
type manualLedger interface {
	ExistingManualIntents() ([]store.ManualDeploymentIntent, error)
}

// unresolvedHTTPS refuses to start while an HTTPS request an earlier release
// sent has no verified outcome: this release cannot look it up, and starting
// would let its stack be changed under it. It names each one. A record that
// cannot be read refuses too: it is never taken for none. It returns the
// requests, all resolved, when Brine may start.
func (s *Server) unresolvedHTTPS() ([]store.ManualDeploymentIntent, error) {
	// A store that cannot say is not taken for one with none.
	ledger, ok := s.store.(manualLedger)
	if !ok {
		return nil, errors.New("Brine will not start: its stack store cannot read the record of the HTTPS requests an earlier release sent, so it cannot tell whether one has no outcome")
	}
	requests, err := ledger.ExistingManualIntents()
	if errors.Is(err, store.ErrManualBusy) {
		return nil, errors.New("Brine will not start: the data directory is locked by another process (an older Brine still running?), so the record of the HTTPS requests an earlier release sent cannot be checked. Stop it, then start this release")
	}
	if err != nil {
		return nil, fmt.Errorf("Brine will not start: the record of the HTTPS requests an earlier release sent (manual-deployments.json in the data directory) cannot be read, so Brine cannot tell whether one has no outcome. Check it with Brine %s, then start this release", lastHTTPSRelease)
	}
	var open []string
	for _, r := range requests {
		if !r.Resolved {
			open = append(open, fmt.Sprintf("stack %s on target %s: %s request %s has no verified outcome", r.Stack, r.Host, r.Mode, r.Request))
		}
	}
	stacks, err := s.store.List()
	if err != nil {
		return nil, fmt.Errorf("Brine will not start: its stacks cannot be read, so it cannot tell whether an HTTPS request an earlier release sent has no outcome")
	}
	for _, st := range stacks {
		p := st.RemoteGit
		switch {
		case p == nil:
		case p.Request != "":
			open = append(open, fmt.Sprintf("stack %s on target %s: Git deploy request %s has no verified outcome", st.Name, p.Host, p.Request))
		case p.SourceSync != "":
			open = append(open, fmt.Sprintf("stack %s on target %s: source sync request %s has no verified outcome", st.Name, p.Host, p.SourceSync))
		}
	}
	if len(open) > 0 {
		return nil, fmt.Errorf("Brine will not start: HTTPS targets were removed, and %d HTTPS request(s) an earlier release sent have no verified outcome:\n  %s\nResolve each with Brine %s, then start this release", len(open), strings.Join(open, "\n  "), lastHTTPSRelease)
	}
	return requests, nil
}

// retiredHTTPS lists, once, the HTTPS targets an earlier release paired and
// what is still bound to them. Nothing is loaded and no file is written: the
// registry is read for its IDs only, and a registry that cannot be read is
// said so, without stopping Brine.
func (s *Server) retiredHTTPS(ctx context.Context, requests []store.ManualDeploymentIntent) web.RetiredTargets {
	out := web.RetiredTargets{Requests: requests}
	if dir := s.cfg.RemoteRegistryDir; dir != "" {
		targets, err := oldtargets.List(dir)
		if err != nil {
			out.Unreadable = true
			log.Printf("Brine could not read the old HTTPS targets list in %s; the file is left as it is", dir)
		}
		out.Targets = targets
	}
	var stacks, triggers int
	if s.store != nil {
		if list, err := s.store.List(); err == nil {
			for _, st := range list {
				if st.RemoteGit != nil {
					stacks++
				}
			}
		}
	}
	if s.webhooks != nil {
		if list, err := s.webhooks.Triggers(ctx); err == nil {
			for _, t := range list {
				if retiredTarget(t.TargetID) {
					triggers++
				}
			}
		}
	}
	out.Bound = stacks > 0 || triggers > 0
	if len(out.Targets) > 0 || out.Bound || len(requests) > 0 {
		ids := make([]string, 0, len(out.Targets))
		for _, t := range out.Targets {
			ids = append(ids, t.ID)
		}
		log.Printf("HTTPS targets were removed and are not loaded: %d old target(s) [%s], %d stack(s) and %d trigger(s) bound to one. Re-pair each host with the new agent from the Hosts page", len(out.Targets), strings.Join(ids, ", "), stacks, triggers)
	}
	return out
}
