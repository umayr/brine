package agenthost

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
)

// networkEngine is the fake engine with its own networks. With full, it has no
// address range left.
type networkEngine struct {
	Engine
	full    bool
	subnets []string
	made    []engine.NetworkSpec
}

func (e *networkEngine) ReadResourceInventory(context.Context) engine.ResourceInventory {
	return engine.ResourceInventory{Networks: []engine.NetworkResource{{Name: "other", Subnets: e.subnets}}}
}

func (e *networkEngine) CreateNetwork(_ context.Context, spec engine.NetworkSpec) error {
	if e.full && spec.Subnet == "" {
		return errors.New("all predefined address pools have been fully subnetted")
	}
	e.made = append(e.made, spec)
	return nil
}

func (e *networkEngine) RemoveNetwork(context.Context, string) error                { return nil }
func (e *networkEngine) HostRoutes(context.Context, string) ([]engine.Route, error) { return nil, nil }

func TestNewNetworkTakesARangeOnlyWhenTheEngineHasNone(t *testing.T) {
	api := httptest.NewServer(enginefake.New())
	t.Cleanup(api.Close)
	real, err := engine.NewDockerEngineWithHost("tcp://" + strings.TrimPrefix(api.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	block := netip.MustParsePrefix("10.9.0.0/24")
	for name, c := range map[string]struct {
		full          bool
		taken         []string
		subnet, want  string
		gateway, says string
	}{
		"the engine has one":  {want: ""},
		"a subnet of its own": {full: true, subnet: "10.20.0.0/24", want: "10.20.0.0/24"},
		"the engine has none": {full: true, taken: []string{"10.9.0.0/26"}, want: "10.9.0.64/26", gateway: "10.9.0.65"},
		"no range is free":    {full: true, taken: []string{"10.9.0.0/24"}, says: "no /26 of 10.9.0.0/24 is free"},
	} {
		fake := &networkEngine{Engine: real, full: c.full, subnets: c.taken}
		s := &Service{Engine: fake, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, NetworkRange: block}
		out, err := s.CreateNetwork(t.Context(), &agentapi.CreateNetworkRequest{Name: "app", Subnet: c.subnet})
		if err != nil {
			t.Fatal(name, err)
		}
		if c.says != "" {
			if out.GetOutcome() != agentapi.NetworkOutcome_NETWORK_OUTCOME_REFUSED || !strings.Contains(out.GetReason(), c.says) || len(fake.made) != 0 {
				t.Errorf("%s: %v, made %v", name, out, fake.made)
			}
			continue
		}
		want := []engine.NetworkSpec{{Name: "app", Subnet: c.want, Gateway: c.gateway}}
		if out.GetOutcome() != agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE || !slices.Equal(fake.made, want) {
			t.Errorf("%s: %v, made %v", name, out, fake.made)
		}
	}
}
