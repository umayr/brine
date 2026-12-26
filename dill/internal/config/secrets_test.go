package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func secretFixture() *DillConfig {
	return &DillConfig{Name: "demo", Secrets: []SecretRequirement{{Name: "db"}}, Services: map[string]*Service{"app": {Image: "img", Secrets: []SecretGrant{{Name: "db", Target: "/run/secrets/db", UID: 1000, GID: 1000, Mode: 256}}}}}
}
func TestValidateSecrets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*DillConfig)
	}{
		{"name", func(c *DillConfig) { c.Secrets[0].Name = "Bad" }},
		{"duplicate declaration", func(c *DillConfig) { c.Secrets = append(c.Secrets, c.Secrets[0]) }},
		{"reference", func(c *DillConfig) { c.Services["app"].Secrets[0].Name = "other" }},
		{"duplicate grant", func(c *DillConfig) { s := c.Services["app"]; s.Secrets = append(s.Secrets, s.Secrets[0]) }},
		{"traversal", func(c *DillConfig) { c.Services["app"].Secrets[0].Target = "/run/secrets/../x" }},
		{"outside", func(c *DillConfig) { c.Services["app"].Secrets[0].Target = "/run/secrets" }},
		{"uid", func(c *DillConfig) { c.Services["app"].Secrets[0].UID = 2147483648 }},
		{"gid", func(c *DillConfig) { c.Services["app"].Secrets[0].GID = -1 }},
		{"mode", func(c *DillConfig) { c.Services["app"].Secrets[0].Mode = 384 }},
		{"mount ancestor", func(c *DillConfig) {
			c.Services["app"].Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/run"}`)}
		}},
		{"mount descendant", func(c *DillConfig) {
			c.Services["app"].Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/run/secrets/db/a"}`)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := secretFixture()
			tc.change(c)
			if err := ValidateSecrets(c); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	c := secretFixture()
	if err := ValidateSecrets(c); err != nil {
		t.Fatal(err)
	}
}
func TestSecretServiceConfigHash(t *testing.T) {
	t.Parallel()
	c := secretFixture()
	r := map[string][]ResolvedSecret{"app": {{Name: "db", Source: "db-prod", Revision: "r2", Target: "/run/secrets/db", UID: 1000, GID: 1000, Mode: 256, HostPath: "/srv/secrets/db-r2", HostUID: 1000, HostGID: 1000, HostMode: 256}}}
	svc := c.Services["app"]
	h, err := SecretServiceConfigHash("demo", "app", svc, "lab-a", r["app"])
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ResolvedSecret){func(x *ResolvedSecret) { x.Source = "other" }, func(x *ResolvedSecret) { x.Revision = "r3" }, func(x *ResolvedSecret) { x.HostPath = "/other" }} {
		copyR := append([]ResolvedSecret(nil), r["app"]...)
		change(&copyR[0])
		h2, e := SecretServiceConfigHash("demo", "app", svc, "lab-a", copyR)
		if e != nil {
			t.Fatal(e)
		}
		if (copyR[0].HostPath == "/other") != (h == h2) {
			t.Fatalf("unexpected hash %s %s", h, h2)
		}
	}
	h2, _ := SecretServiceConfigHash("demo", "app", svc, "lab-b", r["app"])
	if h == h2 {
		t.Fatal("target unchanged")
	}
	empty := &Service{Image: "img"}
	legacy, _ := ServiceConfigHash("demo", "app", empty)
	extended, _ := SecretServiceConfigHash("demo", "app", empty, "", nil)
	if legacy != extended {
		t.Fatal("legacy hash changed")
	}
}

func TestSecretHashOrderAndGrantChanges(t *testing.T) {
	t.Parallel()
	c := secretFixture()
	svc := c.Services["app"]
	svc.Secrets = append(svc.Secrets, SecretGrant{Name: "api", Target: "/run/secrets/api", UID: 1, GID: 2, Mode: 288})
	refs := []ResolvedSecret{{Name: "db", Source: "s1", Revision: "r1", Target: "/run/secrets/db", UID: 1000, GID: 1000, Mode: 256}, {Name: "api", Source: "s2", Revision: "r2", Target: "/run/secrets/api", UID: 1, GID: 2, Mode: 288}}
	h, err := SecretServiceConfigHash("demo", "app", svc, "lab-a", refs)
	if err != nil {
		t.Fatal(err)
	}
	svc.Secrets[0], svc.Secrets[1] = svc.Secrets[1], svc.Secrets[0]
	refs[0], refs[1] = refs[1], refs[0]
	other, err := SecretServiceConfigHash("demo", "app", svc, "lab-a", refs)
	if err != nil || other != h {
		t.Fatalf("reordering changed hash: %v", err)
	}
	svc.Secrets[0].Mode = 256
	refs[0].Mode = 256
	other, err = SecretServiceConfigHash("demo", "app", svc, "lab-a", refs)
	if err != nil || h == other {
		t.Fatalf("mode did not change hash: %v", err)
	}
	svc.Secrets[0].Target = "/run/secrets/other"
	refs[0].Target = svc.Secrets[0].Target
	third, err := SecretServiceConfigHash("demo", "app", svc, "lab-a", refs)
	if err != nil || third == other {
		t.Fatalf("grant target did not change hash: %v", err)
	}
}
func TestSecretJSONShape(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"name":"demo","services":{"app":{"image":"alpine","secrets":[{"name":"db","target":"/run/secrets/db"}]}},"secrets":[{"name":"db"}]}`)
	var c DillConfig
	if err := decodeStrict(raw, &c); err != nil {
		t.Fatal(err)
	}
	if err := validateDecodedShape(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Services["app"].Secrets[0].Mode != 256 {
		t.Fatal("default mode")
	}
	if err := ValidateRuntime(&c); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(string(raw), `"name":"db","target"`, `"target"`, 1), strings.Replace(string(raw), `"target":"/run/secrets/db"`, `"target":"/run/secrets/db","bad":1`, 1), strings.Replace(string(raw), `"secrets":[{"name":"db"}]`, `"secrets":null`, 1), strings.Replace(string(raw), `"target":"/run/secrets/db"`, `"target":"/run/secrets/db","mode":null`, 1)} {
		var x DillConfig
		err := decodeStrict([]byte(bad), &x)
		if err == nil {
			err = validateDecodedShape([]byte(bad), &x)
		}
		if err == nil {
			t.Fatalf("accepted invalid shape %s", bad)
		}
	}
}

// A job's grants are held to a service's rules, and count as using a secret.
func TestValidateJobSecrets(t *testing.T) {
	t.Parallel()
	job := func() *DillConfig {
		c := secretFixture()
		c.Jobs = map[string]*Job{"migrate": {Image: "img", Command: []string{"true"}, Secrets: c.Services["app"].Secrets}}
		c.Services["app"].Secrets = nil
		return c
	}
	if c := job(); ValidateSecrets(c) != nil || !HasSecretDeclarations(c) || RejectUncheckedSecretDelivery(c) == nil {
		t.Fatal("job grant not counted")
	}
	for name, change := range map[string]func(*Job){
		"reference": func(j *Job) { j.Secrets = []SecretGrant{{Name: "other", Target: "/run/secrets/other", Mode: 256}} },
		"outside":   func(j *Job) { j.Secrets = []SecretGrant{{Name: "db", Target: "/etc/db", Mode: 256}} },
		"mount": func(j *Job) {
			j.Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/run"}`)}
		},
	} {
		c := job()
		change(c.Jobs["migrate"])
		if ValidateSecrets(c) == nil {
			t.Fatal(name, "accepted")
		}
	}
}
