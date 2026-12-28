//go:build linux || darwin

package auth

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestFirstStartShowsSecretsOnceAndStoresOnlyHashes(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	a, first, path, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.User != "admin" || len(first.Password) < 20 || len(first.APIToken) < 20 {
		t.Fatal("generated credentials look wrong")
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte(first.Password)) || bytes.Contains(data, []byte(first.APIToken)) {
		t.Fatal("a secret is stored in the clear", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential file is not private", err)
	}
	b, second, _, err := NewWithCredentials(Config{}, dir)
	if err != nil || second.Password != "" || second.APIToken != "" {
		t.Fatal("secrets were offered again", err)
	}
	for _, started := range []*Authenticator{a, b} {
		if !started.login.verify("admin", first.Password) || started.login.verify("admin", first.APIToken) {
			t.Fatal("wrong sign-in")
		}
		if _, owner, metrics := started.tokenIdentity(first.APIToken); !owner || metrics {
			t.Fatal("wrong token identity")
		}
	}
}

func TestOfflineResetGivesANewPasswordAndRevokesTheMetricsKey(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	a, first, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := useCredentialSession(t, a)
	key, err := a.ManageCredentials(req, CredentialChange{Action: CreateMetricsKey, CurrentPassword: first.Password})
	if err != nil {
		t.Fatal(err)
	}
	user, password, err := ResetStoredOwnerPassword(dir)
	if err != nil || user != "admin" || len(password) < 20 || password == first.Password {
		t.Fatal("reset failed", err)
	}
	restarted, _, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !restarted.login.verify(user, password) || restarted.login.verify(user, first.Password) {
		t.Fatal("wrong sign-in after reset")
	}
	if _, owner, _ := restarted.tokenIdentity(first.APIToken); !owner {
		t.Fatal("API token changed")
	}
	if _, _, metrics := restarted.tokenIdentity(key.Token); metrics || restarted.HasMetricsKey() {
		t.Fatal("metrics key survived the reset")
	}
}

func TestOfflineResetRefusesMissingOrDamagedState(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	path := CredentialsPath(dir)
	refused := func() bool {
		_, password, err := ResetStoredOwnerPassword(dir)
		return err != nil && password == ""
	}
	if !refused() {
		t.Fatal("accepted missing state")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created missing state")
	}
	complete := strings.TrimSpace(syntheticCredentials)
	for _, doc := range []string{
		`{}`,
		syntheticDocument(storedCredentials{User: "u", Password: mustHash("p")}),
		syntheticDocument(storedCredentials{User: "u", APIToken: hashToken("t")}),
		strings.Replace(complete, `"user"`, `"extra": true, "user"`, 1),
		complete + " {}",
		`{"user":"u","password_hash":{"salt":"AA==","key":"AA=="},"api_token_hash":"AA=="}`,
	} {
		putCredentials(t, path, doc)
		if !refused() {
			t.Fatal("accepted a damaged document")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != doc {
			t.Fatal("mutated a refused document")
		}
	}
}

func TestMetricsKeyReadsMetricsAndNothingElse(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	a, first, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := useCredentialSession(t, a)
	manage := func(change CredentialChange) CredentialResult {
		t.Helper()
		change.CurrentPassword = first.Password
		result, err := a.ManageCredentials(req, change)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	status := bearerStatus
	if _, err := a.ManageCredentials(req, CredentialChange{Action: CreateMetricsKey, CurrentPassword: "wrong"}); err == nil || a.HasMetricsKey() {
		t.Fatal("wrong password made a key")
	}
	if _, err := a.ManageCredentials(req, CredentialChange{Action: RevokeMetricsKey, CurrentPassword: first.Password}); err != ErrCredentialNoChange {
		t.Fatal("revoked a key that isn't there", err)
	}
	old := manage(CredentialChange{Action: CreateMetricsKey}).Token
	key := manage(CredentialChange{Action: CreateMetricsKey}).Token
	if status(a, old, "GET", "/metrics") != http.StatusUnauthorized {
		t.Fatal("a replaced key still works")
	}
	if status(a, key, "GET", "/metrics") != http.StatusOK {
		t.Fatal("the key can't read metrics")
	}
	for _, tc := range []struct{ method, path string }{
		{"POST", "/metrics"}, {"HEAD", "/metrics"}, {"GET", "/metrics/"}, {"GET", "/metrics?x=1"}, {"GET", "//metrics"},
		{"GET", "/"}, {"GET", "/api/stacks"}, {"GET", "/api/recipes"}, {"GET", "/api/containers?host=abc"},
		{"POST", "/api/stacks/local/media/stop"}, {"DELETE", "/api/stacks/local/media"}, {"POST", "/settings/general"}, {"GET", "/settings/audit/export"},
	} {
		if got := status(a, key, tc.method, tc.path); got != http.StatusForbidden {
			t.Errorf("metrics key %s %s: %d", tc.method, tc.path, got)
		}
	}
	bytesOnDisk, err := os.ReadFile(CredentialsPath(dir))
	if err != nil || bytes.Contains(bytesOnDisk, []byte(key)) {
		t.Fatal("key stored in the clear", err)
	}
	restarted, _, _, err := NewWithCredentials(Config{}, dir)
	if err != nil || status(restarted, key, "GET", "/metrics") != http.StatusOK {
		t.Fatal("key did not survive a restart", err)
	}
	manage(CredentialChange{Action: RegenerateAPIToken})
	if status(a, key, "GET", "/metrics") != http.StatusOK {
		t.Fatal("a new API token ended the metrics key")
	}
	manage(CredentialChange{Action: RevokeMetricsKey})
	if status(a, key, "GET", "/metrics") != http.StatusUnauthorized || a.HasMetricsKey() {
		t.Fatal("a revoked key still works")
	}
	key = manage(CredentialChange{Action: CreateMetricsKey}).Token
	manage(CredentialChange{Action: UpdateSignIn, NewPassword: "another synthetic password"})
	if status(a, key, "GET", "/metrics") != http.StatusUnauthorized || a.HasMetricsKey() {
		t.Fatal("the key survived a sign-in change")
	}
}

// bearerStatus is what a request with a bearer token gets from the middleware.
func bearerStatus(a *Authenticator, token, method, path string) int {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r)
	return w.Code
}

func TestSignInPageSaysOnlyWhatHelpsNow(t *testing.T) {
	t.Parallel()
	const first, reset, given = "First time here?", "--reset-owner-password", "BRINE_AUTH_PASSWORD"
	page := func(a *Authenticator, password string) string {
		t.Helper()
		a.delay = 0
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		if password != "" {
			req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("user=admin&password="+password))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		a.HandleLogin(w, req)
		return w.Body.String()
	}
	check := func(name, body string, want ...string) {
		t.Helper()
		for _, text := range []string{first, reset, given} {
			if strings.Contains(body, text) != slices.Contains(want, text) {
				t.Errorf("%s: %q said: %v", name, text, strings.Contains(body, text))
			}
		}
	}
	dir := credentialTestDir(t)
	a, made, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	check("a new password", page(a, ""), first)
	check("a wrong one", page(a, "wrong"), reset)
	page(a, made.Password)
	check("once it was used", page(a, ""))
	if a, _, _, err = NewWithCredentials(Config{}, dir); err != nil {
		t.Fatal(err)
	}
	check("after a restart", page(a, ""))
	if a, _, _, err = NewWithCredentials(Config{Password: "correct horse"}, dir); err != nil {
		t.Fatal(err)
	}
	check("a given password", page(a, ""))
	check("a wrong one beside a given", page(a, "wrong"), given)

	a.oidc = &provider{}
	if body := page(a, ""); !strings.Contains(body, `<details class="login-more"><summary>`) || !strings.Contains(body, "Sign in with SSO") {
		t.Error("beside a provider the password is not folded away")
	}
	if body := page(a, "wrong"); !strings.Contains(body, `<details class="login-more" open>`) {
		t.Error("a wrong password is folded away")
	}
}
