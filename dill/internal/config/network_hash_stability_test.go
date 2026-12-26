package config

import "testing"

// The hashes are those from before networks had ranges and services fixed
// addresses: a recipe that uses neither keeps them, so no container is recreated
// by upgrading.
func TestNetworkAddressingKeepsHashes(t *testing.T) {
	t.Parallel()
	cfg := &DillConfig{Engine: "docker", Networks: []NetworkDeclaration{
		{Name: "back", Ownership: NetworkManaged},
		{Name: "db", Ownership: NetworkManaged, Internal: true, Driver: "bridge"},
		{Name: "shared", Ownership: NetworkExternal, EngineName: "lab-shared"},
	}, Services: map[string]*Service{
		"web":   {Image: "web:1", Networks: []NetworkAttachment{{Network: "back", Aliases: []string{"api"}}, {Network: "db"}, {Network: "shared", Aliases: []string{"w"}}, {Network: "default"}}},
		"plain": {Image: "web:1"},
	}}
	if err := BindNetworks(cfg); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"web":   "c345ff405dca692f9405fb678f63b50f29861e483dc1be5b2bb6d8383fcdfca2",
		"plain": "d03c39c013e772cb420169f805f266dea146200e821c47d7284833d24d3dbdd5",
	} {
		if got, err := ServiceConfigHash("app", name, cfg.Services[name]); err != nil || got != want {
			t.Errorf("%s: hash %s (%v); want %s", name, got, err, want)
		}
	}
}
