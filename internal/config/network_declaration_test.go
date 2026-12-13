package config

import (
	"context"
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
	for _, tc := range []struct {
		name string
		cfg  *DillConfig
		want string
	}{
		{"unknown reference", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "nope"}), `unknown network "nope"`},
		{"duplicate declaration", netConfig([]NetworkDeclaration{managedBack, managedBack}), `duplicate network declaration "back"`},
		{"duplicate attachment", netConfig([]NetworkDeclaration{managedBack}, NetworkAttachment{Network: "back"}, NetworkAttachment{Network: "back"}), `duplicate attachment to network "back"`},
		{"non-bridge managed driver", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkManaged, Driver: "macvlan"}}), `unsupported driver "macvlan"`},
		{"external with driver", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkExternal, Driver: "bridge"}}), `must not set a driver`},
		{"engineName on managed", netConfig([]NetworkDeclaration{{Name: "m", Ownership: NetworkManaged, EngineName: "x"}}), `engineName is only valid for external`},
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
  services { ["web"] { image = "x" } }`, `unsupported driver "macvlan"`},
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
	decl := `{"name":"a","ownership":"managed"`
	for _, tc := range []struct{ name, raw, want string }{
		{"nullable engineName and driver", `{"networks":[` + decl + `,"engineName":null,"driver":null}],"services":{"s":{"image":"x"}}}`, ""},
		{"null name", `{"networks":[{"name":null,"ownership":"managed"}],"services":{"s":{"image":"x"}}}`, "name"},
		{"null ownership", `{"networks":[{"name":"a","ownership":null}],"services":{"s":{"image":"x"}}}`, "ownership"},
		{"unknown property", `{"networks":[` + decl + `,"ipam":{}}],"services":{"s":{"image":"x"}}}`, `unknown property "ipam"`},
		{"null aliases", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":"a","aliases":null}]}}}`, "aliases"},
		{"null attachment network", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":null,"aliases":[]}]}}}`, "network"},
		{"unknown attachment property", `{"networks":[` + decl + `}],"services":{"s":{"image":"x","networks":[{"network":"a","aliases":[],"ipv4Address":"10.0.0.2"}]}}}`, `unknown property "ipv4Address"`},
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
