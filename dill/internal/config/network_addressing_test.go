package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func lan() NetworkDeclaration {
	return NetworkDeclaration{Name: "lan", Ownership: NetworkManaged, Driver: DriverMacvlan, Parent: "eth0",
		IPv4: &Subnet{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1", IPRange: "10.0.0.128/25"}}
}

func on(network, ipv4 string) NetworkAttachment {
	return NetworkAttachment{Network: network, IPv4Address: ipv4}
}

func TestNetworkAddressingRefusals(t *testing.T) {
	t.Parallel()
	declare := func(change func(*NetworkDeclaration), atts ...NetworkAttachment) *DillConfig {
		d := lan()
		change(&d)
		return netConfig([]NetworkDeclaration{d}, atts...)
	}
	keep := func(*NetworkDeclaration) {}
	ipvlanMAC := declare(func(d *NetworkDeclaration) { d.Driver = DriverIpvlan }, NetworkAttachment{Network: "lan", MACAddress: "02:00:00:00:00:01"})
	published := declare(keep, on("lan", ""))
	published.Services["web"].Ports = []json.RawMessage{json.RawMessage(`{"target":80,"published":8080,"protocol":"tcp"}`)}
	twice := declare(keep, on("lan", "10.0.0.5"))
	twice.Services["other"] = &Service{Image: "other", Networks: []NetworkAttachment{on("lan", "10.0.0.5")}}
	for name, tc := range map[string]struct {
		cfg  *DillConfig
		want string
	}{
		"no parent":           {declare(func(d *NetworkDeclaration) { d.Parent = "" }), "needs a parent"},
		"no subnet":           {declare(func(d *NetworkDeclaration) { d.IPv4 = nil }), "needs a parent interface and an ipv4 subnet"},
		"parent on bridge":    {declare(func(d *NetworkDeclaration) { d.Driver = "" }), "only valid with the macvlan and ipvlan"},
		"mode of the other":   {declare(func(d *NetworkDeclaration) { d.Mode = "l2" }), `mode "l2" is not one of`},
		"internal":            {declare(func(d *NetworkDeclaration) { d.Internal = true }), "internal cannot be combined"},
		"external subnet":     {declare(func(d *NetworkDeclaration) { d.Ownership, d.Driver, d.Parent = NetworkExternal, "", "" }), "only valid for managed"},
		"host bits":           {declare(func(d *NetworkDeclaration) { d.IPv4.Subnet = "10.0.0.5/24" }), "ipv4.subnet"},
		"gateway outside":     {declare(func(d *NetworkDeclaration) { d.IPv4.Gateway = "10.0.1.1" }), "ipv4.gateway"},
		"range outside":       {declare(func(d *NetworkDeclaration) { d.IPv4.IPRange = "10.0.1.0/25" }), "ipv4.ipRange"},
		"address outside":     {declare(keep, on("lan", "10.0.1.5")), "is not an address in 10.0.0.0/24"},
		"address broadcast":   {declare(keep, on("lan", "10.0.0.255")), "broadcast"},
		"address is gateway":  {declare(keep, on("lan", "10.0.0.1")), "is the gateway"},
		"address twice":       {twice, "is also given to service"},
		"address on default":  {declare(keep, on(DefaultNetwork, "10.0.0.5")), "needs a managed network that declares ipv4"},
		"no ipv6 range":       {declare(keep, NetworkAttachment{Network: "lan", IPv6Address: "fd00::5"}), "declares ipv6"},
		"multicast MAC":       {declare(keep, NetworkAttachment{Network: "lan", MACAddress: "01:00:00:00:00:01"}), "unicast MAC"},
		"MAC on ipvlan":       {ipvlanMAC, "ipvlan"},
		"published port":      {published, "ports cannot be published"},
		"overlapping subnets": {netConfig([]NetworkDeclaration{lan(), {Name: "b", Ownership: NetworkManaged, IPv4: &Subnet{Subnet: "10.0.0.0/16", Gateway: "10.0.0.1"}}}), "overlaps"},
	} {
		if err := bindAndValidate(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v; want %q", name, err, tc.want)
		}
	}
}

func TestNetworkAddressingChangesHash(t *testing.T) {
	t.Parallel()
	hash := func(change func(*NetworkDeclaration, *NetworkAttachment)) string {
		d, a := lan(), NetworkAttachment{Network: "lan"}
		change(&d, &a)
		c := netConfig([]NetworkDeclaration{d}, a)
		if err := bindAndValidate(c); err != nil {
			t.Fatal(err)
		}
		h, err := ServiceConfigHash("app", "web", c.Services["web"])
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash(func(*NetworkDeclaration, *NetworkAttachment) {})
	for name, change := range map[string]func(*NetworkDeclaration, *NetworkAttachment){
		"ipv4Address": func(_ *NetworkDeclaration, a *NetworkAttachment) { a.IPv4Address = "10.0.0.5" },
		"macAddress":  func(_ *NetworkDeclaration, a *NetworkAttachment) { a.MACAddress = "02:00:00:00:00:01" },
		"parent":      func(d *NetworkDeclaration, _ *NetworkAttachment) { d.Parent = "eth1" },
		"gateway":     func(d *NetworkDeclaration, _ *NetworkAttachment) { d.IPv4.Gateway = "10.0.0.2" },
	} {
		if hash(change) == base {
			t.Errorf("%s does not change the hash", name)
		}
	}
	if hash(func(d *NetworkDeclaration, _ *NetworkAttachment) { d.Mode = "bridge" }) != base {
		t.Error("the default mode written out changes the hash")
	}
}
