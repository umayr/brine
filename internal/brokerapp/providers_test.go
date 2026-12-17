package brokerapp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProvidersWithoutBrokerStateRequireNoRegistrations(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		path := filepath.Join(dir, "policy.json")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const connections = `"providers":{"Version":1,"Connections":{"vault":{"Vault":{"Endpoint":"https://vault.example","Mount":"kv","PathPrefix":"app","TokenFile":{"Path":"/private/token"}}}}}`
	data := t.TempDir()
	open, err := OpenProviders(data, write(`{"version":1,`+connections+`,"registrations":[]}`))
	if err != nil || open == nil || len(open.ManagedConnections()) != 1 {
		t.Fatal(open, err)
	}
	registered := write(`{"version":1,` + connections + `,"registrations":[{"scope":{"RegistrationID":"r"},"connections":["vault"]}]}`)
	if open, err = OpenProviders(data, registered); open != nil {
		t.Fatal("a registration skipped broker state", err)
	}
	// Any trace of broker state keeps the broker's own fail-closed opening.
	if err = os.WriteFile(filepath.Join(data, "broker-protected"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if open, err = OpenProviders(data, write(`{"version":1,`+connections+`,"registrations":[]}`)); open != nil || err != nil {
		t.Fatal("existing state bypassed", err)
	}
}
