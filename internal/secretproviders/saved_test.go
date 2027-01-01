package secretproviders

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/secrets"
)

func newService(t *testing.T) (*Providers, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

// fakeVault is a Vault KV v2 server whose own token is "fixture-vault-token".
// Its certificate is pasted so the connection trusts it alone.
func fakeVault(t *testing.T) (endpoint, caPem string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/auth/token/lookup-self" || r.Header.Get("X-Vault-Token") != "fixture-vault-token" {
			t.Error("unexpected Vault probe")
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

func vaultSaved(t *testing.T, id string) Saved {
	endpoint, caPem := fakeVault(t)
	return Saved{ID: id, Kind: "vault", Endpoint: endpoint, Mount: "kv", PathPrefix: "app", CAPem: caPem}
}

func TestSavedConnectionsRoundTrip(t *testing.T) {
	p, _ := newService(t)
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	rows := p.List()
	if len(rows) != 1 || rows[0].ID != "vault" || rows[0].Kind != "Vault KV v2" || rows[0].FromFile || rows[0].NeedsCredential {
		t.Fatalf("rows: %+v", rows)
	}
	if err := p.Remove("vault", p.Revision(), nil); err != nil {
		t.Fatal(err)
	}
	if len(p.List()) != 0 {
		t.Fatal("a removed connection is still listed")
	}
}

// The credential file is left out of a backup, so after a restore the connection
// is there and shown as needing its credential again.
func TestSavedConnectionNeedsCredentialAfterRestore(t *testing.T) {
	p, dir := newService(t)
	cred := secrets.Credential{Token: "fixture-vault-token"}
	if err := p.Save(vaultSaved(t, "vault"), cred, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, credentialsFile)); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := restored.List()
	if len(rows) != 1 || !rows[0].NeedsCredential || rows[0].FromFile {
		t.Fatalf("after a restore: %+v", rows)
	}
}

// The file's connections cannot be changed or removed, and a saved connection
// cannot take their name.
func TestFileConnectionsWin(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(file, []byte(`{"version":1,"providers":{"version":1,"connections":{"file-vault":{"vault":{"endpoint":"https://vault.example","mount":"kv","pathPrefix":"app","tokenFile":{"path":"/token"}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := OpenService(file, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := p.List()
	if len(rows) != 1 || !rows[0].FromFile {
		t.Fatalf("file connection: %+v", rows)
	}
	if err := p.Remove("file-vault", p.Revision(), nil); err != ErrFromFile {
		t.Fatalf("removing a file connection: %v", err)
	}
	if err := p.Save(Saved{ID: "file-vault", Kind: "vault", Endpoint: "https://other.example", Mount: "kv", PathPrefix: "app"}, secrets.Credential{Token: "t"}, p.Revision(), true); err != ErrFromFile {
		t.Fatalf("taking a file connection's name: %v", err)
	}
}

// Two pages saving at once: the second is refused, and nothing is lost.
func TestConcurrentSavesRefuseTheSecond(t *testing.T) {
	p, _ := newService(t)
	expect := p.Revision()
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, expect, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(Saved{ID: "infisical", Kind: "infisical", Endpoint: "https://inf.example", ProjectID: "p", Environment: "prod", Folder: "/"}, secrets.Credential{ClientID: "id", ClientSecret: "s"}, expect, true); err != ErrChanged {
		t.Fatalf("a stale save was not refused: %v", err)
	}
	if len(p.List()) != 1 {
		t.Fatal("a stale save changed the connections")
	}
}

// A saved store file that is there but unreadable is never taken for none, and
// never overwritten by a save. The start goes on with the file's connections.
func TestUnreadableSavedStoreIsNeverOverwritten(t *testing.T) {
	p, dir := newService(t)
	if err := p.Save(vaultSaved(t, "vault"), secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, connectionsFile), 0o644); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenService("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if restored.SavedBroken() == nil {
		t.Fatal("an unreadable saved file was read as no connections")
	}
	if err := restored.Save(vaultSaved(t, "other"), secrets.Credential{Token: "fixture-vault-token"}, restored.Revision(), true); err != ErrUnreadable {
		t.Fatalf("a save overwrote an unreadable file: %v", err)
	}
}

// Save tries the connection first: an endpoint that does not answer is refused,
// and nothing is written.
func TestSaveRefusesAnUnreachableConnection(t *testing.T) {
	p, _ := newService(t)
	saved := vaultSaved(t, "vault")
	saved.Endpoint = "https://vault.example" // no server answers here
	if err := p.Save(saved, secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err == nil {
		t.Fatal("an unreachable connection was saved")
	}
	if len(p.List()) != 0 {
		t.Fatal("a refused connection was still written")
	}
}

// A pasted certificate authority lets a connection trust an otherwise unknown
// server, and the save works.
func TestSaveTrustsAPastedCA(t *testing.T) {
	endpoint, caPem := fakeVault(t)
	p, _ := newService(t)
	saved := Saved{ID: "vault", Kind: "vault", Endpoint: endpoint, Mount: "kv", PathPrefix: "app", CAPem: caPem}
	if err := p.Save(saved, secrets.Credential{Token: "fixture-vault-token"}, p.Revision(), true); err != nil {
		t.Fatal(err)
	}
	if len(p.List()) != 1 {
		t.Fatal("the saved connection is missing")
	}
}
