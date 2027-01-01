package secrets

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A connection built from a pasted credential takes it from memory, never from a
// file, and validates the same fields a file connection does.
func TestNewWithCredentialsAcquiresWithoutFiles(t *testing.T) {
	token := "fixture-vault-token"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/kv/data/approved/team/app/config" ||
			r.Header.Get("X-Vault-Token") != token {
			t.Error("unexpected Vault request")
		}
		_, _ = io.WriteString(w, `{"data":{"data":{"password":"`+synthetic+`"},"metadata":{"version":3}}}`)
	}))
	defer srv.Close()

	cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
		"vault": {Vault: &VaultConfig{Endpoint: srv.URL, Mount: "kv", PathPrefix: "approved/team"}},
	}}
	r, err := newRegistry(cfg, Credentials{"vault": {Token: token}}, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	assertAcquisition(t, r, context.Background(), vaultBinding(), synthetic, nil)
}

// A credential in memory skips the file rule, but a connection without one still
// requires its file.
func TestNewWithCredentialsStillValidates(t *testing.T) {
	cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
		"vault": {Vault: &VaultConfig{Endpoint: "https://example.test", Mount: "kv", PathPrefix: "approved"}},
	}}
	if _, err := NewWithCredentials(cfg, nil); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal("a Vault connection without a token or file was accepted")
	}
	if _, err := NewWithCredentials(cfg, Credentials{"vault": {Token: "synthetic-token"}}); err != nil {
		t.Fatalf("a Vault connection with a pasted token was refused: %v", err)
	}
	// A wrong credential is never named in an error.
	if _, err := NewWithCredentials(Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
		"vault": {Vault: &VaultConfig{Endpoint: "not an https origin", Mount: "kv", PathPrefix: "approved"}},
	}}, Credentials{"vault": {Token: "synthetic-token"}}); err == nil || strings.Contains(err.Error(), "synthetic-token") {
		t.Fatal("a validation error did not refuse, or exposed the credential")
	}
}

// A pasted certificate authority is trusted as its own connection's only root,
// and it is never a file path.
func TestPastedCAIsTrusted(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"data":{"password":"`+synthetic+`"},"metadata":{"version":3}}}`)
	}))
	defer srv.Close()
	caPem := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
		"vault": {Vault: &VaultConfig{Endpoint: srv.URL, Mount: "kv", PathPrefix: "approved/team", CAPem: caPem}},
	}}
	r, err := NewWithCredentials(cfg, Credentials{"vault": {Token: "fixture-vault-token"}})
	if err != nil {
		t.Fatal(err)
	}
	// The production client trusts only the pasted authority, so a working
	// acquisition proves the PEM was used.
	assertAcquisition(t, r, context.Background(), vaultBinding(), synthetic, nil)
}

func TestPastedCAIsRefusedWhenInvalidOrWithAFile(t *testing.T) {
	cfg := func(caPem string, caFile *CAFile) Config {
		return Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
			"vault": {Vault: &VaultConfig{Endpoint: "https://example.test", Mount: "kv", PathPrefix: "approved", CAPem: caPem, CAFile: caFile}},
		}}
	}
	if _, err := NewWithCredentials(cfg("not a certificate", nil), Credentials{"vault": {Token: "t"}}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal("a non-PEM authority was accepted")
	}
	if _, err := NewWithCredentials(cfg("", &CAFile{"/ca.pem"}), Credentials{"vault": {Token: "t"}}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal("a missing CA file was accepted")
	}
	// Both a file and pasted PEM is ambiguous and refused.
	if _, err := NewWithCredentials(cfg("not a certificate", &CAFile{"/ca.pem"}), Credentials{"vault": {Token: "t"}}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal("a pasted authority with a file was accepted")
	}
}

// Probe signs in and reads nothing else: Vault's own token lookup, Infisical's
// login.
func TestProbe(t *testing.T) {
	t.Run("vault", func(t *testing.T) {
		const token = "fixture-vault-token"
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/auth/token/lookup-self" || r.Header.Get("X-Vault-Token") != token {
				t.Error("unexpected Vault probe")
			}
			_, _ = io.WriteString(w, `{"data":{}}`)
		}))
		defer srv.Close()
		cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
			"vault": {Vault: &VaultConfig{Endpoint: srv.URL, Mount: "kv", PathPrefix: "approved"}},
		}}
		r, err := newRegistry(cfg, Credentials{"vault": {Token: token}}, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Probe(context.Background(), "vault"); err != nil {
			t.Fatalf("probe: %v", err)
		}
	})
	t.Run("vault denied", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"errors":["denied"]}`)
		}))
		defer srv.Close()
		cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
			"vault": {Vault: &VaultConfig{Endpoint: srv.URL, Mount: "kv", PathPrefix: "approved"}},
		}}
		r, err := newRegistry(cfg, Credentials{"vault": {Token: "wrong"}}, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Probe(context.Background(), "vault"); !errors.Is(err, ErrDenied) {
			t.Fatalf("probe of a denied token: %v", err)
		}
	})
	t.Run("infisical", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/universal-auth/login" {
				t.Error("unexpected Infisical probe")
			}
			_, _ = io.WriteString(w, `{"accessToken":"fixture-access"}`)
		}))
		defer srv.Close()
		cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
			"infisical": {Infisical: &InfisicalConfig{Endpoint: srv.URL, ProjectID: "proj", Environment: "prod", Folder: "/"}},
		}}
		r, err := newRegistry(cfg, Credentials{"infisical": {ClientID: "id", ClientSecret: "secret"}}, srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Probe(context.Background(), "infisical"); err != nil {
			t.Fatalf("probe: %v", err)
		}
	})
}

// A sign-in is keyed by the connection's identity, not its name alone, so a
// token got at one address is never sent to another.
func TestSignInKeyIncludesTheAddressAndCredential(t *testing.T) {
	make := func(endpoint, id, secret string) infisicalProvider {
		return infisicalProvider{name: "infisical", origin: mustOrigin(t, endpoint), clientID: id, clientSecret: secret,
			cfg: InfisicalConfig{Endpoint: endpoint, ProjectID: "proj", Environment: "prod", Folder: "/"}}
	}
	same := make("https://a.example", "id", "secret")
	if same.signInKey() != make("https://a.example", "id", "secret").signInKey() {
		t.Fatal("the same connection has different keys")
	}
	for name, other := range map[string]infisicalProvider{
		"address":    make("https://b.example", "id", "secret"),
		"client id":  make("https://a.example", "other", "secret"),
		"client sec": make("https://a.example", "id", "other"),
		"certificate": func() infisicalProvider {
			p := make("https://a.example", "id", "secret")
			p.cfg.CAPem = "pem"
			return p
		}(),
	} {
		if same.signInKey() == other.signInKey() {
			t.Errorf("a change of %s kept the same key", name)
		}
	}
}

func mustOrigin(t *testing.T, endpoint string) url.URL {
	t.Helper()
	origin, ok := parseOrigin(endpoint, false)
	if !ok {
		t.Fatalf("not an origin: %s", endpoint)
	}
	return origin
}

// A typed credential is validated like one read from a file.
func TestTypedCredentialIsValidated(t *testing.T) {
	cfg := Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
		"vault": {Vault: &VaultConfig{Endpoint: "https://vault.example", Mount: "kv", PathPrefix: "app"}},
	}}
	if _, err := NewWithCredentials(cfg, Credentials{"vault": {Token: "line\nbreak"}}); err == nil || !strings.Contains(err.Error(), "token must be") {
		t.Fatalf("a typed credential with a newline was accepted: %v", err)
	}
	if _, err := NewWithCredentials(cfg, Credentials{"vault": {Token: ""}}); err == nil || !strings.Contains(err.Error(), "token must be") {
		t.Fatalf("an empty typed credential was accepted: %v", err)
	}
}

// A pasted authority takes only certificates: a private key with it is refused,
// never saved or shown.
func TestPastedCARejectsAPrivateKey(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	t.Cleanup(srv.Close)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("synthetic")}))
	try := func(authority string) error {
		_, err := NewWithCredentials(Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
			"vault": {Vault: &VaultConfig{Endpoint: "https://vault.example", Mount: "kv", PathPrefix: "app", CAPem: authority}},
		}}, Credentials{"vault": {Token: "t"}})
		return err
	}
	for name, authority := range map[string]string{
		"a key": key, "a key after": cert + key, "a key before": key + cert,
		"a damaged key before": strings.Replace(key, "-----END", "!\n-----END", 1) + cert,
		"text before":          "synthetic\n" + cert, "text after": cert + "synthetic\n",
	} {
		if err := try(authority); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, authority := range map[string]string{
		"two, apart": "\n" + cert + "\n\n" + cert, "Windows lines": strings.ReplaceAll(cert, "\n", "\r\n"),
	} {
		if err := try(authority); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The operator's own file may hold more, as before.
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, []byte("synthetic\n"+cert+key), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := vaultFixture(t, "https://vault.example", FileRef{"/token"})
	cfg.Connections["vault"].Vault.CAFile = &CAFile{file}
	if _, err := New(cfg); err != nil {
		t.Errorf("the operator's file: %v", err)
	}
}
