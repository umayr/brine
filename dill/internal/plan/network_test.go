package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

const netStack = "lab"

type networkEngine struct {
	enginetest.Empty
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
func (e *networkEngine) LocalImageID(context.Context, string, string) (string, error) { return "", nil }
func (e *networkEngine) ListStack(context.Context, string) ([]string, error)          { return nil, nil }
func (e *networkEngine) PlanNetwork(_ context.Context, _ string, r config.ResolvedNetwork) (string, error) {
	e.planCalls = append(e.planCalls, r.EngineName)
	if r.External {
		if e.missing[r.EngineName] {
			return "", errors.New("external network " + r.EngineName + " does not exist")
		}
		return "reuse external", nil
	}
	if r.Internal {
		return "create managed internal", nil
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

func declCfg(decls []config.NetworkDeclaration, atts ...config.NetworkAttachment) *config.DillConfig {
	c := &config.DillConfig{Name: netStack, Engine: "docker", Networks: decls, Services: map[string]*config.Service{"web": {Image: "web:1", Networks: atts}}}
	if err := config.BindNetworks(c); err != nil {
		panic(err)
	}
	return c
}

func TestDefaultAttachmentPlan(t *testing.T) {
	back := []config.NetworkDeclaration{{Name: "back", Ownership: config.NetworkManaged}}
	old := declCfg(back, config.NetworkAttachment{Network: "back"})
	live := liveFor(t, old, att("lab_back", "web", strings.Repeat("a", 12)))
	cfg := declCfg(back, config.NetworkAttachment{Network: "default"}, config.NetworkAttachment{Network: "back"})
	e := &networkEngine{live: live}
	p := planFor(t, cfg, e)
	if got := fields(p.Changes[0])["network.lab"]; p.Changes[0].Kind != KindRecreate || got != [2]string{"", "attached"} {
		t.Fatalf("default attachment diff: %v %+v", got, p.Changes[0])
	}
	// The implicit network is never verified or listed as a managed action.
	if len(p.Networks) != 1 || p.Networks[0].Name != "lab_back" || len(e.planCalls) != 1 {
		t.Fatalf("network actions: %+v calls=%v", p.Networks, e.planCalls)
	}
	// Once the container is on both networks the plan is a no-op.
	both := liveFor(t, cfg, att("lab", "web", strings.Repeat("a", 12)), att("lab_back", "web", strings.Repeat("a", 12)))
	if p := planFor(t, cfg, &networkEngine{live: both}); p.Changes[0].Kind != KindNoop {
		t.Fatalf("want noop: %+v", p.Changes[0])
	}
}

func TestEngineNameAndInternalChangesAreVisible(t *testing.T) {
	plain := []config.NetworkDeclaration{{Name: "back", Ownership: config.NetworkManaged}}
	old := declCfg(plain, config.NetworkAttachment{Network: "back"})
	live := liveFor(t, old, att("lab_back", "web", strings.Repeat("a", 12)))
	fixed := declCfg([]config.NetworkDeclaration{{Name: "back", Ownership: config.NetworkManaged, EngineName: "authelia"}}, config.NetworkAttachment{Network: "back"})
	ch := planFor(t, fixed, &networkEngine{live: live}).Changes[0]
	got := fields(ch)
	if ch.Kind != KindRecreate || got["network.lab_back"] != [2]string{"attached", ""} || got["network.authelia"] != [2]string{"", "attached"} {
		t.Fatalf("engineName change: %+v", got)
	}
	internal := declCfg([]config.NetworkDeclaration{{Name: "back", Ownership: config.NetworkManaged, Internal: true}}, config.NetworkAttachment{Network: "back"})
	ch = planFor(t, internal, &networkEngine{live: live}).Changes[0]
	if _, ok := fields(ch)["config_hash"]; ch.Kind != KindRecreate || !ok {
		t.Fatalf("internal change must change the service hash: %+v", ch)
	}
	p := planFor(t, internal, &networkEngine{})
	if len(p.Networks) != 1 || p.Networks[0].Action != "create managed internal" {
		t.Fatalf("network actions: %+v", p.Networks)
	}
	var b strings.Builder
	if err := Render(p, &b); err != nil || !strings.Contains(b.String(), "create managed internal network lab_back\n") {
		t.Fatalf("render: %v %q", err, b.String())
	}
}

// Docker lists a configured hostname as an alias on every network of the container.
func TestHostnameAliasIsNotDrift(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		cfg := netCfg(config.NetworkAttachment{Network: "back", Aliases: []string{"db"}})
		cfg.Services["web"].Hostname = "box"
		aliases := []string{"db", "box", "web", strings.Repeat("a", 12)}
		if explicit {
			cfg.Services["web"].Networks[0].Aliases = []string{"db", "box"}
		}
		live := liveFor(t, cfg, att("lab_back", aliases...))
		live.Hostname = "box"
		p := planFor(t, cfg, &networkEngine{live: live})
		if p.Changes[0].Kind != KindNoop {
			t.Errorf("explicit=%v: want noop, got %+v", explicit, p.Changes[0])
		}
	}
	// A hostname alias the service never configured is still drift.
	cfg := netCfg(config.NetworkAttachment{Network: "back"})
	live := liveFor(t, cfg, att("lab_back", "web", "box"))
	if p := planFor(t, cfg, &networkEngine{live: live}); p.Changes[0].Kind == KindNoop {
		t.Errorf("unrelated alias ignored: %+v", p.Changes[0])
	}
}

// The container's own name is left out of what the engine lists, unless the
// recipe asks for it as an alias.
func TestTheContainersNameAsAnAlias(t *testing.T) {
	const name = netStack + "_web"
	for _, tc := range []struct {
		asked, live []string
		want        ChangeKind
	}{
		{[]string{name, "api"}, []string{name, "api"}, KindNoop},
		{[]string{"api"}, []string{name, "api"}, KindNoop},
		{[]string{name, "api"}, []string{"api"}, KindRecreate},
	} {
		cfg := netCfg(config.NetworkAttachment{Network: "shared", Aliases: tc.asked})
		p := planFor(t, cfg, &networkEngine{live: liveFor(t, cfg, att("lab-shared", tc.live...))})
		if p.Changes[0].Kind != tc.want {
			t.Errorf("asked %q, live %q: want %v, got %+v", tc.asked, tc.live, tc.want, p.Changes[0])
		}
	}
}

func TestFixedAddressPlan(t *testing.T) {
	lan := []config.NetworkDeclaration{{Name: "back", Ownership: config.NetworkManaged,
		IPv4: &config.Subnet{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1"}}}
	cfg := declCfg(lan, config.NetworkAttachment{Network: "back", IPv4Address: "10.0.0.5", MACAddress: "02:00:00:00:00:01"})
	applied := att("lab_back", "web")
	applied.IPv4Address, applied.MACAddress = "10.0.0.5", "02:00:00:00:00:01"
	const want = "attached ipv4Address=10.0.0.5 macAddress=02:00:00:00:00:01"

	for name, live := range map[string]orchestrator.NetworkAttachment{
		"as applied": applied,
		// A stopped container reports no address.
		"unreported": att("lab_back", "web"),
	} {
		if ch := planFor(t, cfg, &networkEngine{live: liveFor(t, cfg, live)}).Changes[0]; ch.Kind != KindNoop {
			t.Errorf("%s: %+v", name, ch)
		}
	}
	other := applied
	other.IPv4Address = "10.0.0.9"
	ch := planFor(t, cfg, &networkEngine{live: liveFor(t, cfg, other)}).Changes[0]
	if got := fields(ch)["network.lab_back"]; got != [2]string{"attached ipv4Address=10.0.0.9 macAddress=02:00:00:00:00:01", want} {
		t.Errorf("changed outside Dill: %v", got)
	}
	// Adding the addresses to a running recipe is named in the plan.
	before := declCfg(lan, config.NetworkAttachment{Network: "back"})
	ch = planFor(t, cfg, &networkEngine{live: liveFor(t, before, att("lab_back", "web"))}).Changes[0]
	if got := fields(ch)["network.lab_back"]; ch.Kind != KindRecreate || got != [2]string{"attached", want} {
		t.Errorf("addresses added: %v %+v", got, ch)
	}
}
