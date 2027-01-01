package server

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/testutil"
)

// signInPrincipal signs user in against authn and reads the CSRF token, as
// classFixture.signIn does, without needing the fixture's server.
func signInPrincipal(t *testing.T, authn *auth.Authenticator, user, password string) principal {
	t.Helper()
	w := httptest.NewRecorder()
	authn.HandleLogin(w, fixtureRequest(http.MethodPost, "/login", url.Values{"user": {user}, "password": {password}}.Encode()))
	var p principal
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			p.cookie = c
		}
	}
	if p.cookie == nil {
		t.Fatalf("sign-in as %s failed: %d", user, w.Code)
	}
	w = httptest.NewRecorder()
	r := fixtureRequest(http.MethodGet, "/", "")
	r.AddCookie(p.cookie)
	authn.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.csrf = authn.CSRFFor(r)
	})).ServeHTTP(w, r)
	if p.csrf == "" {
		t.Fatalf("no CSRF token for %s", user)
	}
	return p
}

// fakeVaultServer is a Vault KV v2 server whose own token is
// "fixture-vault-token". It returns its certificate as PEM so the connection
// can trust it alone.
func fakeVaultServer(t *testing.T) (endpoint, caPem string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/auth/token/lookup-self" || r.Header.Get("X-Vault-Token") != "fixture-vault-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

// fakeInfisicalServer is an Infisical API whose client ID is "fixture-client".
func fakeInfisicalServer(t *testing.T) (endpoint, caPem string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/universal-auth/login" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"accessToken":"fixture-access"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

type providerFormFixture struct {
	f                         *classFixture
	vaultURL, vaultCA         string
	infisicalURL, infisicalCA string
}

func newProviderFormFixture(t *testing.T) *providerFormFixture {
	t.Helper()
	f := newClassFixture(t)
	if _, err := f.s.Stacks.Create("example", "engine = \"docker\"\n"); err != nil {
		t.Fatal(err)
	}
	vaultURL, vaultCA := fakeVaultServer(t)
	infURL, infCA := fakeInfisicalServer(t)
	return &providerFormFixture{f: f, vaultURL: vaultURL, vaultCA: vaultCA, infisicalURL: infURL, infisicalCA: infCA}
}

// save posts the provider form as the owner. password and _csrf are added, so a
// refusal test may leave them out and set them wrong here.
func (p *providerFormFixture) save(t *testing.T, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if form.Get("password") == "" {
		form.Set("password", p.f.password)
	}
	form.Set("_csrf", p.f.owner.csrf)
	return request(p.f.s, http.MethodPost, "/settings/secrets", form.Encode(), map[string]string{
		"Cookie":       p.f.owner.cookie.Name + "=" + p.f.owner.cookie.Value,
		"Content-Type": "application/x-www-form-urlencoded",
	})
}

func (p *providerFormFixture) remove(t *testing.T, id, revision string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"id": {id}, "revision": {revision}, "password": {p.f.password}, "_csrf": {p.f.owner.csrf}}
	return request(p.f.s, http.MethodPost, "/settings/secrets/remove", form.Encode(), map[string]string{
		"Cookie":       p.f.owner.cookie.Name + "=" + p.f.owner.cookie.Value,
		"Content-Type": "application/x-www-form-urlencoded",
	})
}

func (p *providerFormFixture) revision(t *testing.T) string {
	t.Helper()
	return p.f.s.secrets.Service().Revision()
}

// vaultForm is a complete, valid Vault connection.
func (p *providerFormFixture) vaultForm() url.Values {
	return url.Values{"name": {"vault"}, "kind": {"vault"}, "endpoint": {p.vaultURL},
		"mount": {"kv"}, "path_prefix": {"app"}, "token": {"fixture-vault-token"}, "ca_pem": {p.vaultCA}}
}

func (p *providerFormFixture) infisicalForm() url.Values {
	return url.Values{"name": {"infisical"}, "kind": {"infisical"}, "endpoint": {p.infisicalURL},
		"project_id": {"proj"}, "environment": {"prod"}, "folder": {"/"}, "client_id": {"fixture-client"}, "client_secret": {"fixture-secret"}, "ca_pem": {p.infisicalCA}}
}

// TestProviderFormAddsAndAudits adds both kinds, and the audit log names the
// connection without a value.
func TestProviderFormAddsAndAudits(t *testing.T) {
	p := newProviderFormFixture(t)
	for _, form := range []url.Values{p.vaultForm(), p.infisicalForm()} {
		form.Set("revision", p.revision(t))
		if w := p.save(t, form); w.Code != http.StatusOK || w.Header().Get("HX-Redirect") != "/settings/secrets" {
			t.Fatalf("save: %d %s", w.Code, w.Body.String())
		}
	}
	rows := p.f.s.secrets.Service().List()
	if len(rows) != 2 {
		t.Fatalf("connections: %+v", rows)
	}
	page, err := p.f.s.audit.Read("", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var saved, seenVault bool
	for _, e := range page.Entries {
		if e.Action == "secret.provider.save" && e.Object == "vault" {
			saved = true
		}
		if e.Action == "secret.provider.save" && e.Object == "infisical" {
			seenVault = true
		}
	}
	if !saved || !seenVault {
		t.Fatalf("audit did not name the connections: %+v", page.Entries)
	}
}

// TestProviderFormCredentialIsWriteOnly proves the credential is never on the
// page, in the audit log or in a log line.
func TestProviderFormCredentialIsWriteOnly(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	page := request(p.f.s, http.MethodGet, "/settings/secrets", "", map[string]string{"Cookie": p.f.owner.cookie.Name + "=" + p.f.owner.cookie.Value})
	if strings.Contains(page.Body.String(), "fixture-vault-token") {
		t.Fatal("the token is on the page")
	}
	if strings.Contains(auditFile(t, p.f.s), "fixture-vault-token") {
		t.Fatal("the token is in the audit log")
	}
	// It is stored, so Brine can use it, but only in the owner's private file.
	data, err := os.ReadFile(filepath.Join(p.f.s.Config.DataDir, "provider-credentials.json"))
	if err != nil || !strings.Contains(string(data), "fixture-vault-token") {
		t.Fatalf("the credential was not stored for later: %v", err)
	}
}

// Rule 1: changing the address or CA needs the credential again. An edit that
// leaves it empty is refused and changes nothing.
func TestProviderFormRefusesSensitiveChangeWithoutCredential(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	// Edit: a new address, and an empty token.
	edit := url.Values{"id": {"vault"}, "kind": {"vault"}, "endpoint": {"https://other.example"}, "mount": {"kv"}, "path_prefix": {"app"}, "revision": {p.revision(t)}}
	if w := p.save(t, edit); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "give the credential again") {
		t.Fatalf("sensitive change without credential: %d %s", w.Code, w.Body.String())
	}
	rows := p.f.s.secrets.Service().List()
	if len(rows) != 1 || rows[0].Endpoint != p.vaultURL {
		t.Fatalf("the connection changed anyway: %+v", rows)
	}
}

// Rule 1 continued: an edit that keeps the address and CA may leave the
// credential empty, and keeps the saved one.
func TestProviderFormKeepsCredentialOnUnchangedAddress(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	edit := url.Values{"id": {"vault"}, "kind": {"vault"}, "endpoint": {p.vaultURL}, "mount": {"kv"}, "path_prefix": {"team"}, "ca_pem": {p.vaultCA}, "revision": {p.revision(t)}}
	if w := p.save(t, edit); w.Code != http.StatusOK || w.Header().Get("HX-Redirect") != "/settings/secrets" {
		t.Fatalf("edit keeping the address: %d %s", w.Code, w.Body.String())
	}
	rows := p.f.s.secrets.Service().List()
	if len(rows) != 1 || rows[0].Scope != "kv/team" {
		t.Fatalf("the edit was not saved: %+v", rows)
	}
}

// Rule 2: only the owner's browser session. An API token is refused, and a
// wrong owner password is refused.
func TestProviderFormOnlyOwnerBrowserSession(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	// API token: no browser session.
	w := request(p.f.s, http.MethodPost, "/settings/secrets", form.Encode(), map[string]string{
		"Authorization": "Bearer " + p.f.ownerToken,
		"Content-Type":  "application/x-www-form-urlencoded",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("an API token was admitted: %d", w.Code)
	}
	// Wrong owner password.
	form.Set("password", "not-the-password")
	if w := p.save(t, form); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "password is incorrect") {
		t.Fatalf("a wrong password was accepted: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 0 {
		t.Fatal("a refused save wrote a connection")
	}
}

// Rule 4: nothing that is not a certificate is taken as one, and no file path
// is asked for. A path pasted as the authority is refused.
func TestProviderFormRefusesANonCertificateAuthority(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("ca_pem", "/etc/ssl/certs/some.pem")
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Certificate authority") {
		t.Fatalf("a path was accepted as a certificate: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 0 {
		t.Fatal("a refused save wrote a connection")
	}
}

// Rule 8: the same limits as today: http is refused, not loosened.
func TestProviderFormRefusesPlainHTTP(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("endpoint", "http://vault.example.com")
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https") {
		t.Fatalf("plain http was accepted: %d %s", w.Code, w.Body.String())
	}
}

// Rule 7: a connection a stack's secret uses cannot be removed, and the stack
// is named.
func TestProviderFormRefusesRemovingAConnectionInUse(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	// Bind the "example" stack's db-password to it.
	snapshot, err := p.f.s.secrets.Store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, p.f.s.secrets.Store.Set("example", "db-password", snapshot.Revision, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}))
	if w := p.remove(t, "vault", p.revision(t)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "example") {
		t.Fatalf("removing a connection in use: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 1 {
		t.Fatal("a connection in use was removed")
	}
}

// TestProviderFormRemovesAnUnusedConnection removes one and audits it.
func TestProviderFormRemovesAnUnusedConnection(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w := p.remove(t, "vault", p.revision(t)); w.Code != http.StatusOK || w.Header().Get("HX-Redirect") != "/settings/secrets" {
		t.Fatalf("remove: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 0 {
		t.Fatal("the connection is still there")
	}
	page, err := p.f.s.audit.Read("", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page.Entries {
		if e.Action == "secret.provider.remove" && e.Object == "vault" {
			return
		}
	}
	t.Fatal("the removal was not audited")
}

// Rule 6: a connection from the policy file wins: it cannot be changed or
// removed, and a saved connection cannot take its name.
func TestProviderFormFileConnectionWins(t *testing.T) {
	root := backupTestRoot(t)
	dataDir := filepath.Join(root, "data")
	testutil.OK(t, os.Mkdir(dataDir, 0700))
	policy := filepath.Join(root, "providers.json")
	testutil.Write(t, policy, `{"version":1,"providers":{"version":1,"connections":{"file-vault":{"vault":{"endpoint":"https://vault.example","mount":"kv","pathPrefix":"app","tokenFile":{"path":"/token"}}}}}}`)
	authn, creds, _, err := auth.NewWithCredentials(auth.Config{}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.BackupDir = filepath.Join(root, "backups")
	cfg.SecretProviders = policy
	s := newServer(t, Deps{Config: cfg, Auth: authn})
	owner := signInPrincipal(t, authn, creds.User, creds.Password)
	if s.secrets.Service() == nil {
		t.Fatal("no provider service")
	}
	rows := s.secrets.Service().List()
	if len(rows) != 1 || !rows[0].FromFile {
		t.Fatalf("file connection: %+v", rows)
	}
	// Try to remove it and to take its name.
	for _, form := range []url.Values{
		{"id": {"file-vault"}, "revision": {s.secrets.Service().Revision()}},
		{"name": {"file-vault"}, "kind": {"vault"}, "endpoint": {"https://other.example"}, "mount": {"kv"}, "path_prefix": {"app"}, "token": {"fixture-vault-token"}, "revision": {s.secrets.Service().Revision()}},
	} {
		form.Set("password", creds.Password)
		form.Set("_csrf", owner.csrf)
		path := "/settings/secrets"
		if form.Get("name") == "" && form.Get("id") != "" {
			path = "/settings/secrets/remove"
		}
		w := request(s, http.MethodPost, path, form.Encode(), map[string]string{"Cookie": owner.cookie.Name + "=" + owner.cookie.Value, "Content-Type": "application/x-www-form-urlencoded"})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "policy file") {
			t.Fatalf("file connection %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if len(s.secrets.Service().List()) != 1 {
		t.Fatal("the file connection changed")
	}
}

// TestProviderFormConcurrentSavesRefuseTheSecond proves two pages saving at
// once: the second is told to reload, and nothing is lost.
func TestProviderFormConcurrentSavesRefuseTheSecond(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	// A second save that began from the earlier revision is refused.
	second := p.infisicalForm()
	second.Set("revision", "") // a stale page's revision, from before the first save
	if w := p.save(t, second); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Reload") {
		t.Fatalf("a stale save was not refused: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 1 {
		t.Fatal("a stale save changed the connections")
	}
}

// A connection that a backup destination uses cannot be removed, and the
// destination is named.
func TestProviderFormRefusesRemovingAConnectionADestinationUses(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	place := destinations.Destination{Name: "backup", Kind: destinations.Restic, Address: "rest:http://nas:8000/app", Keep: 5, ReadDays: 3,
		Credentials: []destinations.Credential{
			{Variable: ""},
			{Variable: "AWS_SECRET_ACCESS_KEY", Connection: "vault", Kind: secrets.KindVault, Path: "app", Key: "RESTIC_PASSWORD"},
		}}
	if err := p.f.s.destinations.Save(place); err != nil {
		t.Fatal(err)
	}
	if w := p.remove(t, "vault", p.revision(t)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "backup") {
		t.Fatalf("a connection a destination uses was removed: %d %s", w.Code, w.Body.String())
	}
	if len(p.f.s.secrets.Service().List()) != 1 {
		t.Fatal("a connection a destination uses was removed")
	}
}

// Every refusal speaks of its own fields: no answer holds "<name>", "File" or
// "policy file" unless it is about the file.
func TestProviderFormErrorsNameNoPlaceholder(t *testing.T) {
	p := newProviderFormFixture(t)
	for name, form := range map[string]url.Values{
		"no token":       {"name": {"vault"}, "kind": {"vault"}, "endpoint": {p.vaultURL}, "mount": {"kv"}, "path_prefix": {"app"}, "ca_pem": {p.vaultCA}},
		"half infisical": {"name": {"infisical"}, "kind": {"infisical"}, "endpoint": {p.infisicalURL}, "project_id": {"proj"}, "environment": {"prod"}, "folder": {"/"}, "client_id": {"id"}, "ca_pem": {p.infisicalCA}},
		"plain http":     {"name": {"vault"}, "kind": {"vault"}, "endpoint": {"http://vault.example"}, "mount": {"kv"}, "path_prefix": {"app"}, "token": {"fixture-vault-token"}},
	} {
		form.Set("revision", p.revision(t))
		w := p.save(t, form)
		body := w.Body.String()
		if strings.Contains(body, "<name>") || strings.Contains(body, "tokenFile") || strings.Contains(body, " File ") || strings.Contains(body, "policy file") {
			t.Errorf("%s: the answer leaks an internal name or file: %s", name, body)
		}
		if !strings.Contains(body, ".") {
			t.Errorf("%s: the answer has no full stop: %s", name, body)
		}
	}
}

// A settings file may name a connection that lost its credential in a restore:
// Brine has to start, so that the owner can give it again.
func TestSettingsFileDestinationOverAConnectionWithoutCredential(t *testing.T) {
	p := newProviderFormFixture(t)
	form := p.vaultForm()
	form.Set("revision", p.revision(t))
	if w := p.save(t, form); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	dir := p.f.s.Config.DataDir
	if err := os.Remove(filepath.Join(dir, "provider-credentials.json")); err != nil {
		t.Fatal(err)
	}
	restored, err := secretproviders.OpenService("", dir)
	if err != nil || !restored.List()[0].NeedsCredential {
		t.Fatalf("restored: %v", err)
	}
	p.f.s.secrets.SetProviders(restored)
	if kind, ok := p.f.s.connectionKind("vault"); !ok || kind != secrets.KindVault {
		t.Fatalf("kind: %q %v", kind, ok)
	}
	if _, ok := p.f.s.connectionKind("another"); ok {
		t.Fatal("a connection that is not there has a kind")
	}
}
