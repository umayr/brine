package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func netConfig(nets []NetworkDeclaration, atts ...NetworkAttachment) *DillConfig {
	return &DillConfig{Engine: "docker", Networks: nets, Services: map[string]*Service{"web": {Image: "web", Networks: atts}}}
}

func bindAndValidate(c *DillConfig) error {
	if err := BindNetworks(c); err != nil {
		return err
	}
	return ValidateRuntime(c)
}

var (
	managedBack = NetworkDeclaration{Name: "back", Ownership: NetworkManaged}
	externalNet = NetworkDeclaration{Name: "shared", Ownership: NetworkExternal, EngineName: "lab-shared"}
)

func TestNetworkValidationErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  *DillConfig
		want string
	}{
		{"unknown reference", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "nope"}), `unknown network "nope"`},
		{"duplicate declaration", netConfig([]NetworkDeclaration{managedBack, managedBack}), `duplicate network declaration "back"`},
		{"duplicate attachment", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"}, NetworkAttachment{Network: "back"}), `duplicate attachment to network "back"`},
		{"unknown driver", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkManaged, Driver: "overlay"}}), `unsupported driver "overlay"`},
		{"external with driver", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkExternal, Driver: "bridge"}}), `must not set a driver`},
		{"internal on external", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkExternal, Internal: true}}), `internal is only valid for managed`},
		{"reserved default declaration", netConfig([]NetworkDeclaration{{Name: "default", Ownership: NetworkManaged}}), `reserved for the implicit stack network`},
		{"managed built-in engine name", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkManaged, EngineName: "host"}}), `built-in engine network`},
		{"managed invalid engine name", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkManaged, EngineName: "a/b"}}), `invalid engineName`},
		{"managed engine name duplicates external", netConfig([]NetworkDeclaration{{Name: "a", Ownership: NetworkExternal, EngineName: "same"}, {Name: "b", Ownership: NetworkManaged, EngineName: "same"}}), `duplicates network "a"`},
		{"duplicate managed engine name", netConfig([]NetworkDeclaration{{Name: "a", Ownership: NetworkManaged, EngineName: "same"}, {Name: "b", Ownership: NetworkManaged, EngineName: "same"}}), `duplicates network "a"`},
		{"built-in host network", netConfig([]NetworkDeclaration{{Name: "host", Ownership: NetworkExternal}}), `built-in engine network`},
		{"built-in bridge network", netConfig([]NetworkDeclaration{{Name: "x", Ownership: NetworkExternal, EngineName: "bridge"}}), `built-in engine network`},
		{"duplicate external engine name", netConfig([]NetworkDeclaration{{Name: "a", Ownership: NetworkExternal, EngineName: "same"}, {Name: "b", Ownership: NetworkExternal, EngineName: "same"}}), `duplicates network "a"`},
		{"bad ownership", netConfig([]NetworkDeclaration{{Name: "a", Ownership: "borrowed"}}), `invalid ownership`},
		{"invalid name", netConfig([]NetworkDeclaration{{Name: "a/b", Ownership: NetworkManaged}}), `invalid network name`},
		{"invalid alias", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back", Aliases: []string{"bad alias"}}), `invalid alias`},
		{"duplicate alias", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back", Aliases: []string{"a", "a"}}), `duplicate alias "a"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := bindAndValidate(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v; want %q", err, tc.want)
			}
		})
	}
	for name, mutate := range map[string]func(*Service){
		"networkMode":  func(s *Service) { s.NetworkMode = "host" },
		"networkOwner": func(s *Service) { s.NetworkOwner = "vpn" },
	} {
		t.Run("attachments with "+name, func(t *testing.T) {
			c := netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"})
			c.Services["vpn"] = &Service{Image: "vpn"}
			mutate(c.Services["web"])
			err := bindAndValidate(c)
			if err == nil || !strings.Contains(err.Error(), "cannot be combined with networkMode or networkOwner") {
				t.Fatalf("error = %v", err)
			}
		})
	}
	t.Run("unbound declarations", func(t *testing.T) {
		c := netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"})
		if err := ValidateRuntime(c); err == nil || !strings.Contains(err.Error(), "unbound network declarations") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestResolveNetworks(t *testing.T) {
	t.Parallel()
	c := netConfig([]NetworkDeclaration{managedBack, externalNet},
		NetworkAttachment{Network: "shared", Aliases: []string{"api"}}, NetworkAttachment{Network: "back", Aliases: []string{"db"}})
	if err := bindAndValidate(c); err != nil {
		t.Fatal(err)
	}
	got, err := c.Services["web"].ResolveNetworks("lab", "web")
	if err != nil {
		t.Fatal(err)
	}
	want := []ResolvedNetwork{
		{Declared: "shared", EngineName: "lab-shared", External: true, Aliases: []string{"api"}},
		{Declared: "back", EngineName: "lab_back", Aliases: []string{"db", "web"}},
	}
	// Sorted by engine name: external "lab-shared" precedes managed "lab_back".
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved = %#v\nwant %#v", got, want)
	}
	if legacy, err := (&Service{Image: "x"}).ResolveNetworks("lab", "web"); err != nil || legacy != nil {
		t.Fatalf("legacy service must resolve to no attachments: %v %v", legacy, err)
	}
}

func hashFor(t *testing.T, c *DillConfig) string {
	t.Helper()
	if err := bindAndValidate(c); err != nil {
		t.Fatal(err)
	}
	h, err := ServiceConfigHash("lab", "web", c.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestNetworkAttachmentHash(t *testing.T) {
	t.Parallel()
	decls := []NetworkDeclaration{managedBack, externalNet}
	base := hashFor(t, netConfig(decls, NetworkAttachment{Network: "back"}))
	for name, c := range map[string]*DillConfig{
		"adds attachment": netConfig(decls, NetworkAttachment{Network: "back"}, NetworkAttachment{Network: "shared"}),
		"adds alias":      netConfig(decls, NetworkAttachment{Network: "back", Aliases: []string{"db"}}),
		"swaps network":   netConfig(decls, NetworkAttachment{Network: "shared"}),
	} {
		if hashFor(t, c) == base {
			t.Errorf("%s did not change the hash", name)
		}
	}
	if hashFor(t, netConfig(decls)) == base {
		t.Error("removing every attachment did not change the hash")
	}
	// Declaration and alias order are not semantic.
	a := hashFor(t, netConfig(decls, NetworkAttachment{Network: "back", Aliases: []string{"x", "y"}}, NetworkAttachment{Network: "shared"}))
	b := hashFor(t, netConfig([]NetworkDeclaration{externalNet, managedBack}, NetworkAttachment{Network: "shared"}, NetworkAttachment{Network: "back", Aliases: []string{"y", "x"}}))
	if a != b {
		t.Error("attachment/alias order changed the hash")
	}
	// Implicit service-name alias on a managed network is not a user change.
	if hashFor(t, netConfig(decls, NetworkAttachment{Network: "back", Aliases: []string{"web"}})) != base {
		t.Error("declaring the implicit service alias changed the hash")
	}
}

func TestLegacyHashIgnoresNetworks(t *testing.T) {
	t.Parallel()
	svc := &Service{Image: "app:1"}
	payload, err := serviceHashPayload("lab", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "Networks") {
		t.Fatalf("legacy payload gained a Networks field: %s", payload)
	}
	// Declared-but-unattached networks do not affect a service.
	plain, _ := ServiceConfigHash("lab", "web", svc)
	c := netConfig([]NetworkDeclaration{managedBack})
	c.Services["web"].Image = "app:1"
	if got := hashFor(t, c); got != plain {
		t.Fatal("unreferenced declaration changed a legacy service hash")
	}
}

func TestNetworksActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(body string) (*DillConfig, error) {
		path := filepath.Join(t.TempDir(), "compose.pkl")
		src := fmt.Sprintf("amends \"file://%s\"\nconfig {\n%s\n}\n", schema, body)
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	cfg, err := load(`
  networks {
    new Network { name = "back" }
    new Network { name = "shared"; ownership = "external"; engineName = "lab-shared" }
  }
  services {
    ["web"] {
      image = "nginx"
      networks = new Listing {
        new NetworkAttachment { network = "back"; aliases { "db"; "primary" } }
        new NetworkAttachment { network = "shared" }
      }
    }
    ["legacy"] { image = "nginx" }
  }`)
	if err != nil {
		t.Fatal(err)
	}
	web := cfg.Services["web"]
	if len(cfg.Networks) != 2 || len(web.Networks) != 2 || web.Networks[0].Aliases[1] != "primary" || len(web.DeclaredNetworks) != 2 {
		t.Fatalf("decoded: %#v %#v", cfg.Networks, web.Networks)
	}
	if len(cfg.Services["legacy"].Networks) != 0 {
		t.Fatal("legacy service gained attachments")
	}
	for name, tc := range map[string]struct{ body, want string }{
		"unknown ref": {`networks { new Network { name = "a" } }
  services { ["web"] { image = "x"; networks = new Listing { new NetworkAttachment { network = "b" } } } }`, `unknown network "b"`},
		"duplicate decl": {`networks { new Network { name = "a" }; new Network { name = "a" } }
  services { ["web"] { image = "x" } }`, `duplicate network declaration "a"`},
		"bad driver": {`networks { new Network { name = "a"; driver = "macvlan" } }
  services { ["web"] { image = "x" } }`, `"macvlan"`},
		"with mode": {`networks { new Network { name = "a" } }
  services { ["web"] { image = "x"; networkMode = "host"; networks = new Listing { new NetworkAttachment { network = "a" } } } }`, `cannot be combined`},
		"bad ownership": {`networks { new Network { name = "a"; ownership = "other" } }
  services { ["web"] { image = "x" } }`, `ownership`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v; want %q", err, tc.want)
			}
		})
	}
}

func TestNetworkJSONBoundaries(t *testing.T) {
	t.Parallel()
	decl := `{"name":"a","ownership":"managed"`
	for _, tc := range []struct{ name, raw, want string }{
		{"nullable engineName and driver", `{"networks":[` + decl + `,"engineName":null,"driver":null}],"services":{"s":{"image":"x"}}}`, ""},
		{"null name", `{"networks":[{"name":null,"ownership":"managed"}],"services":{"s":{"image":"x"}}}`, "name"},
		{"null ownership", `{"networks":[{"name":"a","ownership":null}],"services":{"s":{"image":"x"}}}`, "ownership"},
		{"unknown property", `{"networks":[` + decl + `,"ipam":{}}],"services":{"s":{"image":"x"}}}`, `unknown property "ipam"`},
		{"null aliases", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":"a","aliases":null}]}}}`, "aliases"},
		{"null attachment network", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":null,"aliases":[]}]}}}`, "network"},
		{"unknown attachment property", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":"a","aliases":[],"priority":1}]}}}`, `unknown property "priority"`},
		{"valid attachment", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":"a","aliases":["x"]}]}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg DillConfig
			err := decodeStrict([]byte(tc.raw), &cfg)
			if err == nil {
				if err = validateDecodedShape([]byte(tc.raw), &cfg); err == nil {
					if err = BindNetworks(&cfg); err == nil {
						err = ValidateRuntime(&cfg)
					}
				}
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v; want %q", err, tc.want)
			}
		})
	}
}

func TestHostAndNoneNetworkModes(t *testing.T) {
	t.Parallel()
	port := []byte(`{"target":80}`)
	for _, mode := range []string{"host", "none"} {
		ok := &DillConfig{Engine: "docker", Services: map[string]*Service{"web": {Image: "web", NetworkMode: mode}}}
		if err := bindAndValidate(ok); err != nil {
			t.Fatalf("%s without ports: %v", mode, err)
		}
		withPorts := &DillConfig{Engine: "docker", Services: map[string]*Service{"web": {Image: "web", NetworkMode: mode, Ports: []json.RawMessage{port}}}}
		if err := bindAndValidate(withPorts); err == nil || !strings.Contains(err.Error(), "ports cannot be published") {
			t.Fatalf("%s with ports: %v", mode, err)
		}
		withNets := netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"})
		withNets.Services["web"].NetworkMode = mode
		if err := bindAndValidate(withNets); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
			t.Fatalf("%s with networks: %v", mode, err)
		}
		def := netConfig(nil, NetworkAttachment{Network: "default"})
		def.Services["web"].NetworkMode = mode
		if err := bindAndValidate(def); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
			t.Fatalf("%s with default attachment: %v", mode, err)
		}
	}
	// Other engine-native modes keep their legacy behaviour, including ports.
	legacy := &DillConfig{Engine: "docker", Services: map[string]*Service{"web": {Image: "web", NetworkMode: "bridge", Ports: []json.RawMessage{port}}}}
	if err := bindAndValidate(legacy); err != nil {
		t.Fatalf("bridge with ports: %v", err)
	}
}

func TestDefaultNetworkAttachment(t *testing.T) {
	t.Parallel()
	c := netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"}, NetworkAttachment{Network: "default", Aliases: []string{"edge"}})
	if err := bindAndValidate(c); err != nil {
		t.Fatal(err)
	}
	got, err := c.Services["web"].ResolveNetworks("lab", "web")
	if err != nil {
		t.Fatal(err)
	}
	want := []ResolvedNetwork{
		{Declared: "default", EngineName: "lab", Implicit: true, Aliases: []string{"edge", "web"}},
		{Declared: "back", EngineName: "lab_back", Aliases: []string{"web"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved = %#v\nwant %#v", got, want)
	}
	// default needs no declaration at all, and cannot be attached twice.
	if err := bindAndValidate(netConfig(nil, NetworkAttachment{Network: "default"})); err != nil {
		t.Fatalf("undeclared default: %v", err)
	}
	if err := bindAndValidate(netConfig(nil, NetworkAttachment{Network: "default"}, NetworkAttachment{Network: "default"})); err == nil || !strings.Contains(err.Error(), "duplicate attachment") {
		t.Fatalf("duplicate default: %v", err)
	}
	if hashFor(t, netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"})) == hashFor(t, netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"}, NetworkAttachment{Network: "default"})) {
		t.Error("adding the default attachment did not change the hash")
	}
}

func TestManagedEngineNameAndInternal(t *testing.T) {
	t.Parallel()
	fixed := NetworkDeclaration{Name: "back", Ownership: NetworkManaged, EngineName: "authelia"}
	c := netConfig([]NetworkDeclaration{fixed}, NetworkAttachment{Network: "back"})
	if err := bindAndValidate(c); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Services["web"].ResolveNetworks("lab", "web")
	if len(got) != 1 || got[0].EngineName != "authelia" || got[0].External || got[0].Declared != "back" || !reflect.DeepEqual(got[0].Aliases, []string{"web"}) {
		t.Fatalf("resolved = %#v", got)
	}
	base := hashFor(t, netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"}))
	named := hashFor(t, netConfig([]NetworkDeclaration{fixed}, NetworkAttachment{Network: "back"}))
	internal := hashFor(t, netConfig([]NetworkDeclaration{{Name: "back", Ownership: NetworkManaged, Internal: true}}, NetworkAttachment{Network: "back"}))
	if base == named || base == internal || named == internal {
		t.Errorf("engineName/internal must change the hash: %s %s %s", base, named, internal)
	}
	ic := netConfig([]NetworkDeclaration{{Name: "back", Ownership: NetworkManaged, Internal: true}}, NetworkAttachment{Network: "back"})
	_ = bindAndValidate(ic)
	if r, _ := ic.Services["web"].ResolveNetworks("lab", "web"); !r[0].Internal {
		t.Error("internal flag not resolved")
	}
}

func TestUsesStackNetwork(t *testing.T) {
	t.Parallel()
	declared, own := NetworkAttachment{Network: "back"}, NetworkAttachment{Network: DefaultNetwork}
	snapshot := &Snapshot{Image: "tool"}
	for name, tc := range map[string]struct {
		services map[string]*Service
		jobs     map[string]*Job
		want     bool
	}{
		"by default":             {services: map[string]*Service{"web": {}}, want: true},
		"by name":                {services: map[string]*Service{"web": {Networks: []NetworkAttachment{declared, own}}}, want: true},
		"one of two":             {services: map[string]*Service{"web": {NetworkMode: "host"}, "db": {}}, want: true},
		"declared network":       {services: map[string]*Service{"web": {Networks: []NetworkAttachment{declared}}}},
		"host":                   {services: map[string]*Service{"web": {NetworkMode: "host"}}},
		"none":                   {services: map[string]*Service{"web": {NetworkMode: "none"}}},
		"the engine's bridge":    {services: map[string]*Service{"web": {NetworkMode: "bridge"}}},
		"another's":              {services: map[string]*Service{"vpn": {NetworkMode: "none"}, "web": {NetworkOwner: "vpn"}}},
		"another's, by default":  {services: map[string]*Service{"vpn": {}, "web": {NetworkOwner: "vpn"}}, want: true},
		"job":                    {services: map[string]*Service{"web": {NetworkMode: "host"}}, jobs: map[string]*Job{"migrate": {}}, want: true},
		"manual job":             {services: map[string]*Service{"web": {NetworkMode: "host"}}, jobs: map[string]*Job{"check": {Trigger: "manual"}}, want: true},
		"snapshot of host's":     {services: map[string]*Service{"db": {NetworkMode: "host", Snapshot: snapshot}}, want: true},
		"no service and no jobs": {},
	} {
		if got := (&DillConfig{Services: tc.services, Jobs: tc.jobs}).UsesStackNetwork(); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
