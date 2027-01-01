package secretproviders

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/secrets"
)

// The server's file wins in the registry too: a saved connection whose name the
// file has is skipped, so the page shows the file's address and values come from
// it, not from the saved one that cannot be removed.
func TestReloadSkipsASavedNameTheFileHas(t *testing.T) {
	dir := t.TempDir()
	p, err := OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, caPem := fakeVault(t)
	if err := p.Save(Saved{ID: "vault", Kind: "vault", Endpoint: endpoint, Mount: "kv", PathPrefix: "app", CAPem: caPem}, secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(policy, []byte(`{"version":1,"providers":{"version":1,"connections":{"vault":{"vault":{"endpoint":"https://file.example","mount":"kv","pathPrefix":"app","tokenFile":{"path":"/token"}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenService(policy, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := restarted.List()
	if len(rows) != 1 || !rows[0].FromFile || rows[0].Endpoint != "https://file.example" {
		t.Fatalf("the file did not win: %+v", rows)
	}
	// The saved one's server fails the test when anything but a probe reaches it.
	binding := secrets.Selector{Version: secrets.SchemaVersion, Connection: "vault", Vault: &secrets.VaultSelector{Path: "web", Key: "password"}}
	if _, err := restarted.View().Acquire(t.Context(), binding); err == nil || err == secrets.ErrInvalidSelector {
		t.Fatalf("the file's token file is missing, yet: %v", err)
	}
}

// A credential whose identity does not match its connection's is never used: the
// connection is shown as needing its credential again. This is the crash between
// the two writes, and a restored connections file beside a stale credentials file.
func TestCredentialBelongingToAnotherAddressIsNotUsed(t *testing.T) {
	p, dir := newService(t)
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	conns, creds, err := p.store.list()
	if err != nil {
		t.Fatal(err)
	}
	// Change the address without changing the credential's identity stamp.
	conns[0].Endpoint = "https://other.example"
	if err := p.store.write(conns, creds); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := restarted.List()
	if len(rows) != 1 || !rows[0].NeedsCredential {
		t.Fatalf("a credential for another address was used: %+v", rows)
	}
}

// An add with a taken name is refused, and an edit cannot change the kind.
func TestAddTakenNameAndKindChangeAreRefused(t *testing.T) {
	p, _ := newService(t)
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	// Add with the taken name.
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != ErrTaken {
		t.Fatalf("an add with a taken name: %v", err)
	}
	// Edit changing the kind.
	if err := p.Save(Saved{ID: "vault", Kind: "infisical", Endpoint: "https://inf.example", ProjectID: "p", Environment: "prod", Folder: "/"}, secrets.Credential{ClientID: "id", ClientSecret: "s"}, p.Revision(), false); err != ErrKindChange {
		t.Fatalf("an edit changing the kind: %v", err)
	}
}

// A save that cannot become a registry writes nothing: the would-be state is
// built before anything is written.
func TestSaveRefusesAStateThatCannotBecomeARegistry(t *testing.T) {
	dir := t.TempDir()
	// A policy file with 256 connections; one more saved connection would exceed
	// the limit, so the save is refused and nothing is written.
	var b strings.Builder
	b.WriteString(`{"version":1,"providers":{"version":1,"connections":{`)
	for i := 0; i < 256; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"file-%d":{"vault":{"endpoint":"https://vault.example","mount":"kv","pathPrefix":"app","tokenFile":{"path":"/token"}}}`, i)
	}
	b.WriteString(`}}}`)
	policy := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(policy, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := OpenService(policy, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Save(vaultSaved(t, "extra"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err == nil {
		t.Fatal("a save that cannot become a registry was written")
	}
	if len(p.List()) != 256 {
		t.Fatalf("a refused save changed the connections: %d", len(p.List()))
	}

	// Saved while there was room: Brine starts with the file's alone, says so,
	// and giving a restored one its credential is refused as an add is.
	p, err = OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	extra := vaultSaved(t, "extra")
	if err := p.Save(extra, secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	p, err = OpenService(policy, dir)
	if err != nil || p.SavedBroken() == nil || len(p.List()) != 256 {
		t.Fatalf("with one too many: %v, %v, %d connections", err, p.SavedBroken(), len(p.List()))
	}
	if err := os.Remove(filepath.Join(dir, credentialsFile)); err != nil {
		t.Fatal(err)
	}
	p, err = OpenService(policy, dir)
	if err != nil || p.SavedBroken() != nil || len(p.List()) != 257 {
		t.Fatalf("without its credential: %v, %v, %d connections", err, p.SavedBroken(), len(p.List()))
	}
	if err := p.Save(extra, secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), false); err == nil {
		t.Fatal("an edit that cannot become a registry was written")
	}
	if _, err := os.Stat(filepath.Join(dir, credentialsFile)); !os.IsNotExist(err) {
		t.Fatalf("the refused credential was written: %v", err)
	}
}

// Remove re-checks what uses the connection under the same lock as the delete.
func TestRemoveRefusesWhenStillInUse(t *testing.T) {
	p, _ := newService(t)
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	err := p.Remove("vault", p.Revision(), func() error { return &InUse{Names: []string{"homepage"}} })
	var inUse *InUse
	if !errors.As(err, &inUse) || !strings.Contains(inUse.Error(), "homepage") {
		t.Fatalf("a connection still in use was removed: %v", err)
	}
	if len(p.List()) != 1 {
		t.Fatal("a connection in use was removed")
	}
}
