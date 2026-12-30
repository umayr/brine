package core

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// networkEngine is a saveEngine that knows about declared networks.
type networkEngine struct {
	*saveEngine
	made    []config.ResolvedNetwork
	missing bool // the external network is not there
	single  bool // a container joins one network only
}

func (e networkEngine) CheckNetworkAttachments(service string, n int) error {
	if e.single && n > 1 {
		return orchestrator.ValidateMultiNetwork("podman", "4.9.3", 4, service, n)
	}
	return nil
}

func (e *networkEngine) EnsureAddressedNetworks(_ context.Context, _ string, nets []config.ResolvedNetwork) error {
	if e.missing {
		return &orchestrator.MissingNetworkError{Name: "authelia", Declared: "shared"}
	}
	e.made = nets
	e.log = append(e.log, "networks")
	return nil
}

// A save's and a restore's containers join the stack's network and the
// service's, without its aliases and addresses.
func TestSnapshotNetworks(t *testing.T) {
	declared := map[string]config.NetworkDeclaration{
		"back":   {Name: "back", Ownership: config.NetworkManaged, Internal: true},
		"shared": {Name: "shared", Ownership: config.NetworkExternal, EngineName: "authelia"},
	}
	both := []config.NetworkAttachment{{Network: "back", Aliases: []string{"postgres"}, IPv4Address: "10.1.0.5", MACAddress: "02:00:00:00:00:01"},
		{Network: "shared", Aliases: []string{"sql"}, IPv6Address: "fd00::5"}}
	for name, test := range map[string]struct {
		service         config.Service
		missing, single bool
		want            []string // the engine networks, or nil for the stack's alone
		refused         bool
	}{
		"none declared":       {},
		"host network":        {service: config.Service{NetworkMode: "host"}},
		"only the default":    {service: config.Service{Networks: []config.NetworkAttachment{{Network: "default", Aliases: []string{"sql"}}}}},
		"own networks":        {service: config.Service{Networks: both}, want: []string{"app", "app_back", "authelia"}},
		"and the default":     {service: config.Service{Networks: append([]config.NetworkAttachment{{Network: "default"}}, both...)}, want: []string{"app", "app_back", "authelia"}},
		"one network only":    {service: config.Service{Networks: both}, single: true},
		"an external missing": {service: config.Service{Networks: both}, missing: true, refused: true},
	} {
		for _, operation := range []string{"save", "restore"} {
			t.Run(name+"/"+operation, func(t *testing.T) {
				svc := test.service
				spec := restoreSpec
				svc.Image, svc.Snapshot, svc.DeclaredNetworks = "db", &spec, declared
				engine := &networkEngine{saveEngine: &saveEngine{running: true, named: "old", result: orchestrator.JobResult{Known: true}},
					missing: test.missing, single: test.single}
				cfg := &Config{Services: map[string]*config.Service{"db": &svc}}
				records := &saveRecords{log: &engine.log}
				var err error
				if operation == "save" {
					err = NewDataSaver(engine, cfg, "app", "request", records).Save(context.Background(), "db", time.Minute, func() error { return nil })
				} else {
					run := &snapshotRun{engine: engine, stack: "app", recorder: records, notes: &restoreRecords{log: &engine.log},
						restores: map[string]Restore{"db": {SnapshotID: "snap", SkipSafety: true}}}
					if err := run.findRestores(context.Background(), cfg, cfg.Services, []string{"db"}); err != nil {
						t.Fatal(err)
					}
					err = run.restore(context.Background(), "db")
				}
				if test.refused {
					if err == nil || !strings.Contains(err.Error(), `external network "authelia"`) || len(engine.log) != 0 {
						t.Fatalf("want a refusal before anything: %v %v", err, engine.log)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, n := range engine.spec.Networks {
					got = append(got, n.EngineName)
					if len(n.Aliases) != 0 || n.IPv4Address != "" || n.IPv6Address != "" || n.MACAddress != "" {
						t.Errorf("%s has the service's own: %+v", n.EngineName, n)
					}
				}
				if engine.spec.Network != "app" || !slices.Equal(got, test.want) || len(engine.made) != len(test.want) {
					t.Fatalf("network %q, networks %v, made %v", engine.spec.Network, got, engine.made)
				}
				// The networks are there before the service is stopped.
				if test.want != nil && slices.Index(engine.log, "networks") > slices.Index(engine.log, "stop old") {
					t.Fatal(engine.log)
				}
			})
		}
	}
}
