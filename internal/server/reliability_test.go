package server

import (
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// What the samples of a host say becomes an ordinary start of the service that
// waited, with its record in History and the audit log.
func TestAnAppIsStartedOnceItsStorageIsBack(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("deploy: %+v", got)
	}
	ctx := t.Context()
	now := time.Now()
	s.keeper.now = func() time.Time { return now }

	container := func(service, state string, holds bool) engine.ContainerInfo {
		return engine.ContainerInfo{ID: service, Name: "example-" + service, Stack: "example", State: state, HoldsStorage: holds,
			Labels: map[string]string{"dill.managed": "true", "dill.stack": "example", "dill.service": service}}
	}
	list := []engine.ContainerInfo{container("web", "exited", true), container("db", "running", false)}
	sample := func(storage agentapi.StorageState) {
		t.Helper()
		host.storage = &agentapi.CheckStorageResponse{Waiting: []string{"web"}, Storage: []*agentapi.HeldStorage{{Services: []string{"web"}, State: storage}}}
		if err := s.observeRuntime(ctx, runtimeSample{target: webhooks.Resource{ID: hostTargetID("h1"), Name: "edge", Kind: "host"}, listed: list,
			inspected: map[string]*engine.ContainerInfo{"web": &list[0], "db": &list[1]}, deploys: func(*store.Stack) bool { return true }}); err != nil {
			t.Fatal(err)
		}
		s.keeper.workers.Wait()
		now = now.Add(time.Minute)
	}
	st, err := s.Stacks.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	waiting := func() int { w, _ := s.keeper.waiting(s.keptTarget(st), webhookStackID(st)); return len(w) }

	sample(agentapi.StorageState_STORAGE_STATE_MISSING)
	if waiting() != 1 || host.appliesNow() != 1 {
		t.Fatalf("waiting %d, applies %d", waiting(), host.appliesNow())
	}
	sample(agentapi.StorageState_STORAGE_STATE_PRESENT)
	if host.appliesNow() != 2 || host.last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_START || len(host.last.GetServices()) != 1 || host.last.GetServices()[0] != "web" || waiting() != 0 {
		t.Fatalf("applies %d, last %v, waiting %d", host.appliesNow(), host.last, waiting())
	}
	started := 0
	for _, rec := range records(t, s) {
		if rec.Action == hostdeploy.ActionStart && rec.Actor == "Brine (reliability)" && rec.Outcome == hostdeploy.OutcomeSucceeded {
			started++
		}
	}
	if started != 1 {
		t.Errorf("%d starts in History", started)
	}
	page, err := s.audit.Read("", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, e := range page.Entries {
		if e.Action == "stack.start" && e.Actor == "brine" && e.Stack == "example" {
			results = append(results, e.Result)
		}
	}
	if len(results) != 2 {
		t.Errorf("audit: %v", results)
	}
}

// With one service stopped from its page, the keeper starts the others, without
// what they depend on, and says nothing of the stopped one.
func TestAServiceAPersonStoppedIsNotStarted(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("deploy: %+v", got)
	}
	st, err := s.Stacks.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.deploys.RunServices(t.Context(), st.ID, "admin", hostdeploy.ActionStop, []string{"db"}); err != nil {
		t.Fatal(err)
	}
	container := func(service string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: service, Name: "example-" + service, Stack: "example", State: "exited", HoldsStorage: true,
			Labels: map[string]string{"dill.managed": "true", "dill.stack": "example", "dill.service": service}}
	}
	// side shares db's network, so it cannot start without it.
	list := []engine.ContainerInfo{container("web"), container("db"), container("side")}
	list[2].NetworkOf = "db"
	host.storage = &agentapi.CheckStorageResponse{Waiting: []string{"db", "side", "web"}, Storage: []*agentapi.HeldStorage{{Services: []string{"db", "side", "web"}, State: agentapi.StorageState_STORAGE_STATE_PRESENT}}}
	applies := host.appliesNow()
	if err := s.observeRuntime(t.Context(), runtimeSample{target: webhooks.Resource{ID: hostTargetID("h1"), Name: "edge", Kind: "host"}, listed: list,
		inspected: map[string]*engine.ContainerInfo{"web": &list[0], "db": &list[1], "side": &list[2]}, deploys: func(*store.Stack) bool { return true }}); err != nil {
		t.Fatal(err)
	}
	s.keeper.workers.Wait()
	if host.appliesNow() != applies+1 || host.last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_START || !slices.Equal(host.last.GetServices(), []string{"web"}) || !host.last.GetNoDeps() {
		t.Fatalf("applies %d, last %v", host.appliesNow()-applies, host.last)
	}
}
