package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

type fakeNetworks struct {
	nets    map[string]*networkEvidence
	created []string
	failGet bool
}

func (f *fakeNetworks) inspectDeclaredNetwork(_ context.Context, name string) (*networkEvidence, error) {
	if f.failGet {
		return nil, errors.New("daemon unavailable")
	}
	return f.nets[name], nil
}

func (f *fakeNetworks) createDeclaredNetwork(_ context.Context, name string, labels map[string]string, internal bool) error {
	f.created = append(f.created, name)
	if f.nets == nil {
		f.nets = map[string]*networkEvidence{}
	}
	f.nets[name] = &networkEvidence{id: "id", name: name, driver: "bridge", internal: internal, labels: labels}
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
	got := attachmentsFromAliases(map[string][]string{"b": {"y", "x"}, "a": nil})
	if len(got) != 2 || got[0].Network != "a" || got[1].Network != "b" || got[1].Aliases[0] != "x" || got[0].Aliases == nil {
		t.Fatalf("got %+v", got)
	}
}

func TestDisposableAndBrokerProfilesRejectNetworks(t *testing.T) {
	cfg := &config.DillConfig{Networks: []config.NetworkDeclaration{{Name: "n", Ownership: config.NetworkManaged}}, Services: map[string]*config.Service{"a": {Image: "x", PullPolicy: "never"}}}
	if ValidateDisposableConfig(cfg) == nil {
		t.Fatal("disposable profile accepted network declarations")
	}
	cfg = &config.DillConfig{Services: map[string]*config.Service{"a": {Image: "x", PullPolicy: "never", Networks: []config.NetworkAttachment{{Network: "n"}}}}}
	if ValidateDisposableConfig(cfg) == nil || validateBrokerService(cfg.Services["a"]) == nil {
		t.Fatal("restricted profiles accepted attachments")
	}
}

// Every limit is reported, each with its ID, and the first is the error's text.
func TestCapabilityErrorListsEveryLimit(t *testing.T) {
	err := ValidateCapabilities("podman", map[string]*config.Service{
		"a": {Devices: []config.Device{{HostPath: "/dev/null"}}},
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
