package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// Evidence for #16. The config hash stored in the dill.config-hash label is
// plain SHA-256 over a JSON payload that includes environment values. It is
// not keyed or salted, so the hash alone does not expose a value, but anyone
// who can read the label and knows the rest of the service can test guesses.
// This test records that fact; it does not endorse it. Changing it changes
// every deployed hash (see docs/config-hash-policy.md).
func TestConfigHashIsUnsaltedSHA256OverEnvironmentValues(t *testing.T) {
	t.Parallel()
	const value = "SENTINEL-HASH-5d3e8a17c4f2"
	svc := &Service{Image: "app:1", Environment: map[string]string{"DB_PASSWORD": value, "MODE": "prod"}}
	payload, err := serviceHashPayload("stack", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), value) {
		t.Fatal("the hash payload no longer covers environment values")
	}
	sum := sha256.Sum256(payload)
	got, err := ServiceConfigHash("stack", "web", svc)
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash is not plain SHA-256 of the payload: %s %v", got, err)
	}
	if strings.Contains(got, value) {
		t.Fatal("hash contains the value")
	}
	// Offline guessing: with the rest of the service known, a candidate list
	// recovers a low-entropy value from the label alone.
	var found string
	for _, guess := range []string{"hunter2", "password", "changeme", value} {
		trial := &Service{Image: "app:1", Environment: map[string]string{"DB_PASSWORD": guess, "MODE": "prod"}}
		if h, _ := ServiceConfigHash("stack", "web", trial); h == got {
			found = guess
		}
	}
	if found != value {
		t.Fatalf("expected the hash to be testable offline, found %q", found)
	}
}

// Secret-delivering services hash references only: a secret's content, host
// path and ownership on the host never enter the label hash, and the revision
// does. The environment is still covered, as for any service.
func TestSecretServiceConfigHashCoversReferencesNotContentOrHostPath(t *testing.T) {
	t.Parallel()
	svc := &Service{Image: "app:1", Secrets: []SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 256}}}
	ref := ResolvedSecret{Name: "db", Source: "db-prod", Revision: "r1", Target: "/run/secrets/db", Mode: 256, HostPath: "/private/one", HostUID: 1, HostGID: 1, HostMode: 256}
	base, err := SecretServiceConfigHash("stack", "web", svc, "lab", []ResolvedSecret{ref})
	if err != nil {
		t.Fatal(err)
	}
	moved := ref
	moved.HostPath, moved.HostUID, moved.HostGID, moved.HostMode = "/private/two", 2, 2, 0o400
	if h, _ := SecretServiceConfigHash("stack", "web", svc, "lab", []ResolvedSecret{moved}); h != base {
		t.Fatal("host path or host ownership changed the hash")
	}
	rotated := ref
	rotated.Revision = "r2"
	if h, _ := SecretServiceConfigHash("stack", "web", svc, "lab", []ResolvedSecret{rotated}); h == base {
		t.Fatal("a new revision did not change the hash")
	}
	if _, err := ServiceConfigHash("stack", "web", svc); err != ErrSecretUnavailable {
		t.Fatalf("the plain hash must refuse secret-delivering services: %v", err)
	}
}
