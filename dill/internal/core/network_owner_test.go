package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// sharing is a stack in which web runs on vpn's network, and records what the
// deployment removes.
func sharing(others ...string) (*stackEngine, *[]string) {
	e := newStackEngine(append([]string{"vpn", "web"}, others...)...)
	e.boxes["app_web"].network = "container:old-vpn"
	removed := &[]string{}
	e.at = func(op, service string) {
		if op == "remove" {
			*removed = append(*removed, service)
		}
	}
	return e, removed
}

// The recipe drops the owner and keeps the consumer, which no longer uses its
// network. The consumer is no orphan, so sorting the orphans cannot help.
func TestPrunedOwnerGoesAfterItsConsumer(t *testing.T) {
	e, removed := sharing("old")
	if err := deployCut(context.Background(), t, e, map[string]*config.Service{"web": {}}, DeployOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*removed, []string{"web", "old", "vpn"}) {
		t.Error("removed", *removed)
	}
	if e.state("web") != "new:running" || e.state("vpn") != "gone" || e.boxes["app_web"].network != "" {
		t.Error(e.state("web"), e.state("vpn"), e.boxes["app_web"].network)
	}
}

// The recipe no longer says that web uses vpn's network, and replaces both. It
// still has web after vpn, the order that would take the owner first.
func TestReplacedOwnerGoesAfterAConsumerTheRecipeHasLeft(t *testing.T) {
	e, removed := sharing()
	if err := deployCut(context.Background(), t, e, map[string]*config.Service{"vpn": {}, "web": {DependsOn: []string{"vpn"}}}, DeployOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(*removed) == 0 || (*removed)[0] != "web" || e.state("vpn") != "new:running" || e.state("web") != "new:running" {
		t.Error(*removed, e.state("vpn"), e.state("web"))
	}
}

// With nothing on another's network the orphans go first, as ever.
func TestOrphansGoFirstWhenNoneOfThemIsUsed(t *testing.T) {
	e := newStackEngine("vpn", "web", "old")
	e.boxes["app_web"].network = "container:old-vpn"
	var changed []string
	e.at = func(op, service string) {
		if op == "remove" || op == "create" {
			changed = append(changed, op+" "+service)
		}
	}
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn"}}, DeployOptions{})
	if err != nil || len(changed) < 2 || changed[0] != "remove old" || changed[1] != "remove web" {
		t.Error(err, changed)
	}
}

func TestOwnerKeptBecauseItsOrphanConsumerStayed(t *testing.T) {
	e, _ := sharing("db")
	e.fails["remove web"] = errors.New("busy")
	if err := deployCut(context.Background(), t, e, map[string]*config.Service{"db": {}}, DeployOptions{}); err == nil {
		t.Fatal("the deployment succeeded")
	}
	if e.state("vpn") != "old:running" {
		t.Error("vpn is", e.state("vpn"))
	}
}

// A consumer that this deployment neither removes nor replaces, or one that
// cannot be read, stops it before anything changes. A dry run says the same.
func TestOwnerWithAConsumerThatStaysIsRefused(t *testing.T) {
	both := map[string]*config.Service{"vpn": {}, "web": {}}
	for _, tc := range []struct {
		why      string
		services map[string]*config.Service
		options  DeployOptions
		set      func(*stackEngine)
		is       error
	}{
		{why: "kept orphan", services: map[string]*config.Service{"db": {}}, options: DeployOptions{Selection: Selection{NoPrune: true}},
			set: func(e *stackEngine) { e.boxes["app_web"].network = "container:old-db" }},
		{why: "not selected", services: both, options: DeployOptions{Selection: Selection{Services: []string{"vpn"}}}},
		{why: "foreign", services: map[string]*config.Service{"vpn": {}}, is: orchestrator.ErrOwnershipConflict,
			set: func(e *stackEngine) { e.boxes["app_web"].foreign = true }},
		{why: "unreadable", services: both, set: func(e *stackEngine) { e.fails["consumers"] = errors.New("unreadable") }},
		{why: "rollback", services: both, options: DeployOptions{Replacement: Replacement{Rollback: true}}, is: ErrRollbackUnsupported},
	} {
		for _, dry := range []bool{false, true} {
			e, _ := sharing("db")
			if tc.set != nil {
				tc.set(e)
			}
			e.at = func(op, service string) {
				if op != "network" {
					t.Error(tc.why, "changed:", op, service)
				}
			}
			options := tc.options
			options.DryRun = dry
			// Each deployment settles the services it is given.
			services := map[string]*config.Service{}
			for name := range tc.services {
				services[name] = &config.Service{}
			}
			err := deployCut(context.Background(), t, e, services, options)
			if err == nil || tc.is != nil && !errors.Is(err, tc.is) {
				t.Error(tc.why, dry, err)
			} else if tc.why != "unreadable" && tc.why != "rollback" && !strings.Contains(err.Error(), `"app_web" uses the network of`) {
				t.Error(tc.why, "does not say which:", err)
			}
		}
	}
}
