package orchestrator

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	nettypes "go.podman.io/common/libnetwork/types"
)

type fakeNetworks struct {
	stack   []string // the containers
	nets    map[string]*networkEvidence
	created []string
	failGet bool
	used    map[bool][]string
}

func (f *fakeNetworks) inspectDeclaredNetwork(_ context.Context, name string) (*networkEvidence, error) {
	if f.failGet {
		return nil, errors.New("daemon unavailable")
	}
	return f.nets[name], nil
}

func (f *fakeNetworks) ListStack(context.Context, string) ([]string, error) { return f.stack, nil }

func (f *fakeNetworks) HostIdentity(context.Context) (string, string, error) { return "", "", nil }

func (f *fakeNetworks) InspectNetwork(ctx context.Context, name string) (*NetworkInfo, error) {
	return networkInfo(f.inspectDeclaredNetwork(ctx, name))
}

func (f *fakeNetworks) networkSubnets(context.Context) (map[bool][]string, error) {
	return f.used, nil
}

func (f *fakeNetworks) createDeclaredNetwork(_ context.Context, name string, labels map[string]string, internal bool, s *config.NetworkSettings) error {
	f.created = append(f.created, name)
	if f.nets == nil {
		f.nets = map[string]*networkEvidence{}
	}
	f.nets[name] = &networkEvidence{id: "id", name: name, driver: "bridge", internal: internal, labels: labels}
	if s != nil {
		// As an engine reports what it was asked for.
		n := f.nets[name]
		n.parent, n.mode = s.Parent, s.Mode
		if s.Driver != "" {
			n.driver = s.Driver
		}
		for _, subnet := range []*config.Subnet{s.IPv4, s.IPv6} {
			if subnet != nil {
				n.subnets = append(n.subnets, *subnet)
			}
		}
	}
	return nil
}

var (
	managedNet  = config.ResolvedNetwork{Declared: "back", EngineName: "lab_back"}
	externalNet = config.ResolvedNetwork{Declared: "shared", EngineName: "lab-shared", External: true}
)

func TestDeclaredNetworkExternalIsNeverCreated(t *testing.T) {
	f := &fakeNetworks{}
	for _, create := range []bool{false, true} {
		_, err := declaredNetwork(context.Background(), f, "lab", externalNet, create)
		if err == nil || !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), "lab-shared") {
			t.Fatalf("create=%v: err = %v", create, err)
		}
	}
	if len(f.created) != 0 {
		t.Fatalf("external network created: %v", f.created)
	}
	f.nets = map[string]*networkEvidence{"lab-shared": {id: "x", name: "lab-shared", driver: "bridge"}}
	if a, err := declaredNetwork(context.Background(), f, "lab", externalNet, true); err != nil || a != "reuse external" || len(f.created) != 0 {
		t.Fatalf("existing external: %q %v %v", a, err, f.created)
	}
}

func TestCheckStackNetwork(t *testing.T) {
	own := map[string]string{"dill.managed": "true", "dill.stack": "lab"}
	of := func(name string, labels map[string]string) map[string]*networkEvidence {
		return map[string]*networkEvidence{name: {name: name, labels: labels}}
	}
	for name, tc := range map[string]struct {
		stack string
		e     fakeNetworks
		want  string
	}{
		"new":                    {"lab", fakeNetworks{}, ""},
		"its own":                {"lab", fakeNetworks{nets: of("lab", own)}, ""},
		"somebody's":             {"lab", fakeNetworks{nets: of("lab", nil)}, "not owned by stack"},
		"another stack's":        {"lab", fakeNetworks{nets: of("lab", map[string]string{"dill.managed": "true", "dill.stack": "other"})}, "not owned by stack"},
		"somebody's, runs on it": {"lab", fakeNetworks{nets: of("lab", nil), stack: []string{"lab_web"}}, ""},
		"unread":                 {"lab", fakeNetworks{failGet: true, stack: []string{"lab_web"}}, "cannot inspect"},
		"an engine's":            {"host", fakeNetworks{}, "choose another name"},
		"an engine's, runs":      {"host", fakeNetworks{stack: []string{"host_web"}}, ""},
	} {
		err := CheckStackNetwork(context.Background(), &tc.e, tc.stack)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDeclaredNetworkManagedLifecycle(t *testing.T) {
	f := &fakeNetworks{}
	if a, err := declaredNetwork(context.Background(), f, "lab", managedNet, false); err != nil || a != "create managed" || len(f.created) != 0 {
		t.Fatalf("plan-only: %q %v %v", a, err, f.created)
	}
	if a, err := declaredNetwork(context.Background(), f, "lab", managedNet, true); err != nil || a != "reuse managed" || len(f.created) != 1 {
		t.Fatalf("create: %q %v %v", a, err, f.created)
	}
	if f.nets["lab_back"].labels["dill.network"] != "back" || f.nets["lab_back"].labels["dill.stack"] != "lab" || f.nets["lab_back"].labels["dill.managed"] != "true" {
		t.Fatalf("labels: %v", f.nets["lab_back"].labels)
	}
	if _, err := declaredNetwork(context.Background(), f, "lab", managedNet, true); err != nil || len(f.created) != 1 {
		t.Fatalf("reuse must not recreate: %v %v", err, f.created)
	}
}

func TestDeclaredNetworkRejectsForeignOrNonBridgeManaged(t *testing.T) {
	for name, ev := range map[string]*networkEvidence{
		"unlabelled":   {name: "lab_back", driver: "bridge"},
		"other stack":  {name: "lab_back", driver: "bridge", labels: map[string]string{"dill.managed": "true", "dill.stack": "other", "dill.network": "back"}},
		"other decl":   {name: "lab_back", driver: "bridge", labels: map[string]string{"dill.managed": "true", "dill.stack": "lab", "dill.network": "front"}},
		"not managed":  {name: "lab_back", driver: "bridge", labels: map[string]string{"dill.stack": "lab", "dill.network": "back"}},
		"wrong driver": {name: "lab_back", driver: "macvlan", labels: declaredNetworkLabels("lab", "back")},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeNetworks{nets: map[string]*networkEvidence{"lab_back": ev}}
			if _, err := declaredNetwork(context.Background(), f, "lab", managedNet, true); err == nil {
				t.Fatal("reused a network Dill does not own")
			}
			if len(f.created) != 0 {
				t.Fatal("created over an existing network")
			}
		})
	}
	f := &fakeNetworks{failGet: true}
	if _, err := declaredNetwork(context.Background(), f, "lab", managedNet, true); err == nil || len(f.created) != 0 {
		t.Fatalf("inspect failure must not create: %v", err)
	}
}

func TestEnsureDeclaredNetworksStopsBeforeAnyEngineMutationOnMissingExternal(t *testing.T) {
	f := &fakeNetworks{}
	// Sorted by engine name the external network comes first, so nothing is created.
	err := ensureDeclaredNetworks(context.Background(), f, "lab", []config.ResolvedNetwork{externalNet, managedNet})
	if err == nil || len(f.created) != 0 {
		t.Fatalf("err=%v created=%v", err, f.created)
	}
}

func TestAttachmentsFromAliasesAreSorted(t *testing.T) {
	got := sortedAttachments(map[string]NetworkAttachment{"b": {Aliases: []string{"y", "x"}}, "a": {}})
	if len(got) != 2 || got[0].Network != "a" || got[1].Network != "b" || got[1].Aliases[0] != "x" || got[0].Aliases == nil {
		t.Fatalf("got %+v", got)
	}
}

// Every limit is reported, each with its ID, and the first is the error's text.
func TestCapabilityErrorListsEveryLimit(t *testing.T) {
	err := ValidateCapabilities("podman", map[string]*config.Service{
		"a": {Devices: []config.Device{{HostPath: "/dev/a:b"}}},
		"b": {NetworkMode: "bridge"},
	})
	var lacking *CapabilityError
	if !errors.As(err, &lacking) || len(lacking.Limits) != 2 || lacking.Limits[0].ID != LimitDevices ||
		lacking.Limits[1].ID != LimitNetworkMode || lacking.Limits[1].Service != "b" || err.Error() != lacking.Limits[0].Message {
		t.Fatal(err, lacking)
	}
	if err := ValidateMultiNetwork("podman", "4.9.3", 4, "web", 2); !errors.As(err, &lacking) || lacking.Limits[0].ID != LimitMultiNetwork {
		t.Fatal(err)
	}
}

func TestValidateMultiNetworkGate(t *testing.T) {
	for _, tc := range []struct {
		name, engine, version string
		major                 uint64
		attachments           int
		wantErr               bool
	}{
		{"podman 4 multi", "podman", "4.9.3", 4, 2, true},
		{"podman 5 multi", "podman", "5.0.0", 5, 2, false},
		{"podman 4 single", "podman", "4.9.3", 4, 1, false},
		{"podman 4 none", "podman", "4.9.3", 4, 0, false},
		{"docker multi", "docker", "", 0, 3, false},
	} {
		err := ValidateMultiNetwork(tc.engine, tc.version, tc.major, "web", tc.attachments)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if err != nil {
			for _, want := range []string{`"web"`, "4.9.3", "Podman 5"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: error lacks %q: %v", tc.name, want, err)
				}
			}
		}
	}
}

func TestDeclaredNetworkInternal(t *testing.T) {
	internalNet := config.ResolvedNetwork{Declared: "back", EngineName: "lab_back", Internal: true}
	f := &fakeNetworks{}
	if a, err := declaredNetwork(context.Background(), f, "lab", internalNet, false); err != nil || a != "create managed internal" {
		t.Fatalf("plan: %q %v", a, err)
	}
	if _, err := declaredNetwork(context.Background(), f, "lab", internalNet, true); err != nil || !f.nets["lab_back"].internal {
		t.Fatalf("create: %v %+v", err, f.nets["lab_back"])
	}
	if a, err := declaredNetwork(context.Background(), f, "lab", internalNet, false); err != nil || a != "reuse managed" {
		t.Fatalf("reuse: %q %v", a, err)
	}
	// A mismatch in either direction is refused without creating or removing anything.
	for name, tc := range map[string]struct {
		live bool
		want config.ResolvedNetwork
	}{
		"live internal, want open": {true, managedNet},
		"live open, want internal": {false, internalNet},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeNetworks{nets: map[string]*networkEvidence{"lab_back": {name: "lab_back", driver: "bridge", internal: tc.live, labels: declaredNetworkLabels("lab", "back")}}}
			_, err := declaredNetwork(context.Background(), f, "lab", tc.want, true)
			if err == nil || !strings.Contains(err.Error(), "internal=") || !strings.Contains(err.Error(), "never recreates or removes") || len(f.created) != 0 {
				t.Fatalf("err=%v created=%v", err, f.created)
			}
		})
	}
}

func TestDeclaredNetworkFixedEngineNameNeedsOwnershipLabels(t *testing.T) {
	fixed := config.ResolvedNetwork{Declared: "back", EngineName: "authelia"}
	f := &fakeNetworks{nets: map[string]*networkEvidence{"authelia": {name: "authelia", driver: "bridge"}}}
	if _, err := declaredNetwork(context.Background(), f, "lab", fixed, true); err == nil || len(f.created) != 0 {
		t.Fatalf("reused an unlabelled network: %v", err)
	}
	f = &fakeNetworks{}
	if _, err := declaredNetwork(context.Background(), f, "lab", fixed, true); err != nil || f.nets["authelia"].labels["dill.network"] != "back" || f.nets["authelia"].labels["dill.stack"] != "lab" {
		t.Fatalf("create: %v %+v", err, f.nets["authelia"])
	}
	if a, err := declaredNetwork(context.Background(), f, "lab", fixed, false); err != nil || a != "reuse managed" {
		t.Fatalf("reuse: %q %v", a, err)
	}
}

func TestImplicitNetworkIsNeverVerifiedOrCreated(t *testing.T) {
	f := &fakeNetworks{}
	err := ensureDeclaredNetworks(context.Background(), f, "lab", []config.ResolvedNetwork{{Declared: "default", EngineName: "lab", Implicit: true}})
	if err != nil || len(f.created) != 0 {
		t.Fatalf("err=%v created=%v", err, f.created)
	}
}

func TestAddressedNetworkIsReusedOnlyWhenItMatches(t *testing.T) {
	want := &config.NetworkSettings{Driver: "macvlan", Parent: "eth0", Mode: "bridge",
		IPv4: &config.Subnet{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1"}}
	r := managedNet
	r.Settings = want
	f := &fakeNetworks{}
	for _, create := range []bool{true, true} {
		if _, err := declaredNetwork(context.Background(), f, "lab", r, create); err != nil || len(f.created) != 1 {
			t.Fatalf("create and reuse: %v %v", err, f.created)
		}
	}
	made := *f.nets["lab_back"]
	for name, tc := range map[string]struct {
		change func(*networkEvidence, *config.ResolvedNetwork)
		want   string
	}{
		"driver": {func(n *networkEvidence, _ *config.ResolvedNetwork) { n.driver = "ipvlan" }, "driver is ipvlan, the recipe says macvlan"},
		"parent": {func(n *networkEvidence, _ *config.ResolvedNetwork) { n.parent = "eth1" }, "parent is eth1"},
		"mode":   {func(n *networkEvidence, _ *config.ResolvedNetwork) { n.mode = "private" }, "mode is private"},
		"gateway": {func(n *networkEvidence, _ *config.ResolvedNetwork) {
			n.subnets = []config.Subnet{{Subnet: "10.0.0.0/24", Gateway: "10.0.0.2"}}
		}, "gateway 10.0.0.2"},
		"ipv6 added": {func(n *networkEvidence, _ *config.ResolvedNetwork) {
			n.subnets = append(n.subnets, config.Subnet{Subnet: "fd00::/64"})
		}, "ipv6 is subnet fd00::/64"},
		"taken out of the recipe": {func(_ *networkEvidence, r *config.ResolvedNetwork) { r.Settings = nil }, "driver is macvlan, the recipe says bridge"},
	} {
		n, changed := made, r
		tc.change(&n, &changed)
		f.nets["lab_back"] = &n
		if _, err := declaredNetwork(context.Background(), f, "lab", changed, true); err == nil || !strings.Contains(err.Error(), tc.want) || len(f.created) != 1 {
			t.Errorf("%s: %v; want %q", name, err, tc.want)
		}
	}
}

func TestSubnetInUseIsRefusedBeforeCreating(t *testing.T) {
	r := managedNet
	r.Settings = &config.NetworkSettings{IPv4: &config.Subnet{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1"}}
	f := &fakeNetworks{used: map[bool][]string{false: {"other 10.0.0.0/16"}}}
	for _, create := range []bool{false, true} {
		if _, err := declaredNetwork(context.Background(), f, "lab", r, create); err == nil || !strings.Contains(err.Error(), `"other"`) || len(f.created) != 0 {
			t.Fatalf("create=%v: %v %v", create, err, f.created)
		}
	}
}

func TestLeaseRangeRoundTrips(t *testing.T) {
	subnet := netip.MustParsePrefix("10.0.0.0/24")
	for _, r := range []string{"10.0.0.0/24", "10.0.0.0/25", "10.0.0.128/25", "10.0.0.64/28", "10.0.0.7/32"} {
		first, last := leaseRange(subnet, netip.MustParsePrefix(r))
		if got := leasedRange(subnet, &nettypes.LeaseRange{StartIP: first.AsSlice(), EndIP: last.AsSlice()}); got != r {
			t.Errorf("%s came back as %s (%s-%s)", r, got, first, last)
		}
	}
}
