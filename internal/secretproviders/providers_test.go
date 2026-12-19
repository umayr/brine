package secretproviders

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/secrets"
)

func write(t *testing.T, mode os.FileMode, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "providers.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func valid(t *testing.T, extra string) string {
	t.Helper()
	cfg := secrets.Config{Version: 1, Connections: map[string]secrets.ConnectionConfig{"vault": {Vault: &secrets.VaultConfig{Endpoint: "https://vault.invalid", Mount: "kv", PathPrefix: "app", TokenFile: secrets.FileRef{Path: "/not-read"}}}}}
	raw, err := json.Marshal(map[string]any{"version": 1, "providers": cfg})
	if err != nil {
		t.Fatal(err)
	}
	if extra != "" {
		raw = append(raw[:len(raw)-1], []byte(","+extra+"}")...)
	}
	return string(raw)
}

func TestOpenIgnoresRetiredBrokerSections(t *testing.T) {
	p, err := Open(write(t, 0600, valid(t, `"registrations":[],"targets":{}`)))
	if err != nil || p == nil || len(p.ManagedConnections()) != 1 {
		t.Fatalf("a policy with empty broker sections was refused: %v", err)
	}
}

func TestOpenWithoutPathMeansNoProviders(t *testing.T) {
	if p, err := Open(""); p != nil || err != nil {
		t.Fatal("an empty path must mean no providers")
	}
}

func TestOpenRefusesUnsafeOrUnknownPolicies(t *testing.T) {
	for name, path := range map[string]string{
		"group readable": write(t, 0640, valid(t, "")),
		"unknown field":  write(t, 0600, valid(t, `"extra":1`)),
		"wrong version":  write(t, 0600, `{"version":2,"providers":{"version":1}}`),
		"relative":       "providers.json",
		"missing":        filepath.Join(t.TempDir(), "none.json"),
	} {
		if p, err := Open(path); p != nil || err == nil {
			t.Fatalf("%s: policy accepted", name)
		}
	}
}
