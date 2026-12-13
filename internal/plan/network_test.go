package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

const netStack = "lab"

type networkEngine struct {
	orchestrator.Engine
	live      *orchestrator.LiveConfig
	missing   map[string]bool // external engine networks that do not exist
	planCalls []string
}

func (e *networkEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	if e.live == nil {
		return nil, orchestrator.ErrNotFound
	}
	return e.live, nil
}
func (e *networkEngine) LocalImageID(context.Context, string) (string, error) { return "", nil }
func (e *networkEngine) ListStack(context.Context, string) ([]string, error)  { return nil, nil }
func (e *networkEngine) PlanNetwork(_ context.Context, _ string, r config.ResolvedNetwork) (string, error) {
	e.planCalls = append(e.planCalls, r.EngineName)
	if r.External {
		if e.missing[r.EngineName] {
			return "", errors.New("external network " + r.EngineName + " does not exist")
		}
		return "reuse external", nil
	}
	return "create managed", nil
}

func netCfg(atts ...config.NetworkAttachment) *config.DillConfig {
	c := &config.DillConfig{
		Name:   netStack,
		Engine: "docker",
		Networks: []config.NetworkDeclaration{
			{Name: "back", Ownership: config.NetworkManaged},
			{Name: "shared", Ownership: config.NetworkExternal, EngineName: "lab-shared"},
		},
		Services: map[string]*config.Service{"web": {Image: "web:1", Networks: atts}},
	}
	if err := config.BindNetworks(c); err != nil {
		panic(err)
	}
	return c
}

// liveFor builds the container that a previous apply of cfg would have created.
func liveFor(t *testing.T, cfg *config.DillConfig, attachments ...orchestrator.NetworkAttachment) *orchestrator.LiveConfig {
	t.Helper()
	hash, err := config.ServiceConfigHash(netStack, "web", cfg.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	live := &orchestrator.LiveConfig{
		ID: strings.Repeat("a", 64), InspectedName: netStack + "_web", Image: "web:1", NetworksKnown: true, Attachments: attachments,
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": netStack, "dill.service": "web", "dill.config-hash": hash},
	}
	for _, a := range attachments {
		live.Networks = append(live.Networks, a.Network)
	}
	return live
}

func att(network string, aliases ...string) orchestrator.NetworkAttachment {
	return orchestrator.NetworkAttachment{Network: network, Aliases: aliases}
}

func planFor(t *testing.T, cfg *config.DillConfig, e *networkEngine) *Plan {
	t.Helper()
	p, err := Compute(context.Background(), cfg, e, netStack)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func fields(c Change) map[string][2]string {
	out := map[string][2]string{}
	for _, d := range c.Diffs {
		out[d.Field] = [2]string{d.Before, d.After}
	}
	return out
}

func TestLegacyConfigPlansNoChange(t *testing.T) {
	cfg := netCfg()
	cfg.Networks = nil
	_ = config.BindNetworks(cfg)
	// Docker lists the implicit stack network with the service-name alias and the short ID.
	live := liveFor(t, cfg, att(netStack, "web", strings.Repeat("a", 12)))
	p := planFor(t, cfg, &networkEngine{live: live})
	if len(p.Networks) != 0 || len(p.Changes) != 1 || p.Changes[0].Kind != KindNoop {
		t.Fatalf("legacy plan changed: %+v", p)
	}
}

func TestAttachedConfigMatchingLiveIsNoop(t *testing.T) {
	cfg := netCfg(config.NetworkAttachment{Network: "back", Aliases: []string{"db"}}, config.NetworkAttachment{Network: "shared", Aliases: []string{"api"}})
	live := liveFor(t, cfg,
		att("lab-shared", "api", strings.Repeat("a", 12)),
		att("lab_back", "db", "web", strings.Repeat("a", 12)))
	e := &networkEngine{live: live}
	p := planFor(t, cfg, e)
	if p.Changes[0].Kind != KindNoop {
		t.Fatalf("want noop, got %+v", p.Changes[0])
	}
	if len(p.Networks) != 2 || p.Networks[0].Name != "lab-shared" || p.Networks[0].Action != "reuse external" || p.Networks[1].Action != "create managed" {
		t.Fatalf("network actions: %+v", p.Networks)
	}
}

func TestAttachmentEditsAreFieldLevel(t *testing.T) {
	old := netCfg(config.NetworkAttachment{Network: "back"})
	live := liveFor(t, old, att("lab_back", "web", strings.Repeat("a", 12)))
	for _, tc := range []struct {
		name string
		cfg  *config.DillConfig
		want map[string][2]string
	}{
		{"gains a network", netCfg(config.NetworkAttachment{Network: "back"}, config.NetworkAttachment{Network: "shared"}),
			map[string][2]string{"network.lab-shared": {"", "attached"}}},
		{"gains an alias", netCfg(config.NetworkAttachment{Network: "back", Aliases: []string{"db"}}),
			map[string][2]string{"network.lab_back": {"attached", "attached aliases=db"}}},
		{"loses every attachment", func() *config.DillConfig { c := netCfg(); return c }(),
			map[string][2]string{"network.lab_back": {"attached", ""}, "network.lab": {"", "attached"}}},
		{"swaps network", netCfg(config.NetworkAttachment{Network: "shared"}),
			map[string][2]string{"network.lab_back": {"attached", ""}, "network.lab-shared": {"", "attached"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planFor(t, tc.cfg, &networkEngine{live: live})
			ch := p.Changes[0]
			if ch.Kind != KindRecreate {
				t.Fatalf("kind = %v", ch.Kind)
			}
			got := fields(ch)
			if _, ok := got["config_hash"]; !ok {
				t.Error("config_hash diff missing")
			}
			for field, w := range tc.want {
				if got[field] != w {
					t.Errorf("%s = %v; want %v (all: %v)", field, got[field], w, got)
				}
			}
		})
	}
}

func TestManualNetworkDriftIsDetectedWithoutHashChange(t *testing.T) {
	cfg := netCfg(config.NetworkAttachment{Network: "back"})
	live := liveFor(t, cfg, att("lab_back", "web"), att("other", "stray"))
	ch := planFor(t, cfg, &networkEngine{live: live}).Changes[0]
	if ch.Kind != KindRecreate || fields(ch)["network.other"] != [2]string{"attached aliases=stray", ""} {
		t.Fatalf("drift not reported: %+v", ch)
	}
}

func TestMissingExternalNetworkFailsPlanBeforeMutation(t *testing.T) {
	cfg := netCfg(config.NetworkAttachment{Network: "shared"})
	e := &networkEngine{missing: map[string]bool{"lab-shared": true}}
	p, err := Compute(context.Background(), cfg, e, netStack)
	if err == nil || p != nil || !strings.Contains(err.Error(), "lab-shared") || !strings.Contains(err.Error(), `service "web"`) {
		t.Fatalf("plan=%v err=%v", p, err)
	}
}

func TestNetworkPlanRequiresVerifiableEngine(t *testing.T) {
	cfg := netCfg(config.NetworkAttachment{Network: "back"})
	_, err := planNetworks(context.Background(), cfg, struct{ Source }{}, netStack)
	if err == nil || !strings.Contains(err.Error(), "cannot verify declared networks") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderListsNetworkActions(t *testing.T) {
	var b strings.Builder
	p := &Plan{Networks: []NetworkAction{{Name: "lab-shared", Action: "reuse external"}, {Name: "lab_back", Action: "create managed"}}}
	if err := Render(p, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "reuse external network lab-shared\n") || !strings.Contains(b.String(), "create managed network lab_back\n") {
		t.Fatalf("render: %q", b.String())
	}
	var j strings.Builder
	if err := RenderJSON(p, &j); err != nil || !strings.Contains(j.String(), `"networks"`) {
		t.Fatalf("json: %v %s", err, j.String())
	}
}

type gatedEngine struct {
	networkEngine
	err error
}

func (g *gatedEngine) CheckNetworkAttachments(string, int) error { return g.err }

func TestPlanRejectsUnsupportedMultiNetworkBeforeAnyEngineCall(t *testing.T) {
	cfg := netCfg(config.NetworkAttachment{Network: "back"}, config.NetworkAttachment{Network: "shared"})
	e := &gatedEngine{err: errors.New("needs Podman 5")}
	if _, err := Compute(context.Background(), cfg, e, netStack); err == nil || !strings.Contains(err.Error(), "Podman 5") || len(e.planCalls) != 0 {
		t.Fatalf("err=%v planCalls=%v", err, e.planCalls)
	}
}
