package config

import (
	"strings"
	"testing"
)

func TestManagedNamespaceHardEdges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*DillConfig)
	}{
		{"missing owner", func(c *DillConfig) { delete(c.Services, "vpn") }},
		{"self", func(c *DillConfig) { c.Services["app"].NetworkOwner = "app" }},
		{"cycle", func(c *DillConfig) { c.Services["vpn"].DependsOn = []string{"app"} }},
		{"optional owner", func(c *DillConfig) { c.Services["app"].Policies = map[string]DependencyPolicy{"vpn": {Optional: true}} }},
		{"conflicting network", func(c *DillConfig) { c.Services["app"].NetworkMode = "host" }},
		{"owner shares host", func(c *DillConfig) { c.Services["vpn"].NetworkMode = "host" }},
		{"weaker propagation", func(c *DillConfig) {
			c.Services["app"].Policies = map[string]DependencyPolicy{"vpn": {OnReplace: "restart"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &DillConfig{Engine: "docker", Services: map[string]*Service{"app": {Image: "app", NetworkOwner: "vpn"}, "vpn": {Image: "vpn"}}}
			tc.mutate(c)
			err := BindNetworkOwners(c)
			if err == nil {
				err = ValidateRuntime(c)
			}
			if err == nil {
				t.Fatal("accepted conflicting namespace graph")
			}
			if tc.name == "cycle" && !strings.Contains(err.Error(), "cycle detected") {
				t.Fatalf("rejected for the wrong reason: %v", err)
			}
		})
	}
	c := &DillConfig{Engine: "docker", Services: map[string]*Service{"app": {Image: "app", NetworkOwner: "vpn"}, "vpn": {Image: "vpn"}}}
	if err := BindNetworkOwners(c); err != nil {
		t.Fatal(err)
	}
	if err := BindNetworkOwners(c); err != nil {
		t.Fatal(err)
	}
	c.Name, c.Secrets = "app", []SecretRequirement{{Name: "key"}}
	for _, s := range c.Services {
		s.Secrets = []SecretGrant{{Name: "key", Target: "/run/secrets/key", Mode: 0o400}}
	}
	if err := ValidateRuntime(c); err != nil {
		t.Fatal(err)
	}
	s := c.Services["app"]
	if len(s.DependsOn) != 1 || s.Policies["vpn"].OnReplace != "recreate" || s.Conditions["vpn"] != Started {
		t.Fatal("missing or duplicate hard edge")
	}
}
