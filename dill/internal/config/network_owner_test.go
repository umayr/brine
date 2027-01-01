package config

import (
	"encoding/json"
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

// canStop only asks, so a service that shares a network, and the one it shares,
// may have it. No other hook goes with a shared network.
func TestSharedNetworkAllowsOnlyCanStop(t *testing.T) {
	t.Parallel()
	hook, job := []Hook{{Job: "a"}}, []string{"a"}
	for _, on := range []string{"app", "vpn"} {
		for name, row := range map[string]struct {
			hooks LifecycleHooks
			ok    bool
		}{
			"canStop":    {LifecycleHooks{CanStop: job, BeforeUp: []Hook{}}, true},
			"beforeUp":   {LifecycleHooks{BeforeUp: hook}, false},
			"check":      {LifecycleHooks{Check: job}, false},
			"afterUp":    {LifecycleHooks{AfterUp: hook}, false},
			"beforeDown": {LifecycleHooks{BeforeDown: hook}, false},
			"afterDown":  {LifecycleHooks{AfterDown: hook}, false},
			"both":       {LifecycleHooks{CanStop: job, AfterDown: hook}, false},
		} {
			c := &DillConfig{Engine: "docker", Services: map[string]*Service{"app": {Image: "app", NetworkOwner: "vpn"}, "vpn": {Image: "vpn"}}}
			c.Services[on].Hooks = &row.hooks
			if err := BindNetworkOwners(c); (err == nil) != row.ok {
				t.Errorf("%s on %s: %v", name, on, err)
			}
		}
	}
}

// A recipe says `network`, and nothing else gets into the two fields of Go.
func TestDecodeNetworkKey(t *testing.T) {
	decode := func(service string) (string, error) {
		out, err := decodeNetworkKey(json.RawMessage(`{"services":{"web":` + service + `}}`))
		return string(out), err
	}
	for in, want := range map[string]string{
		`{}`:                           `{"services":{"web":{}}}`,
		`{"network":null}`:             `{"services":{"web":{}}}`,
		`{"network":"host"}`:           `{"services":{"web":{"networkMode":"host"}}}`,
		`{"network":{"service":"db"}}`: `{"services":{"web":{"networkOwner":"db"}}}`,
	} {
		if got, err := decode(in); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	for _, in := range []string{
		`{"networkMode":"host"}`, `{"networkOwner":"db"}`, `{"network":""}`, `{"network":{}}`, `{"network":{"service":""}}`,
		`{"network":{"service":"db","other":1}}`, `{"network":{"Service":"db"}}`, `{"network":1}`, `{"network":["host"]}`,
	} {
		if got, err := decode(in); err == nil {
			t.Errorf("%s accepted: %s", in, got)
		}
	}
}
