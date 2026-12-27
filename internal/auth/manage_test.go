//go:build linux || darwin

package auth

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth/rounds"
)

func useCredentialSession(t *testing.T, a *Authenticator) (*http.Request, string) {
	t.Helper()
	a.mu.Lock()
	login := a.login
	a.mu.Unlock()
	id, err := a.newSession(login, RoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/settings/general", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: id})
	sess := a.sessionFromRequest(r)
	if sess == nil {
		t.Fatal("no session")
	}
	return r.WithContext(withInfo(r.Context(), requestInfo{method: "cookie", user: sess.user, csrf: sess.csrf})), id
}

func TestManagedCredentialsPersistAndInvalidate(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	a, creds, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.CredentialFields() != (ManagedFields{true, true, true}) {
		t.Fatal("new file should manage all fields")
	}
	req, _ := useCredentialSession(t, a)
	other, _ := useCredentialSession(t, a)
	oldLogin := a.login
	ctx, cancel, ok := a.SessionContext(other)
	if !ok {
		t.Fatal("second session must be usable")
	}
	defer cancel()
	call := func(action CredentialAction, pw string) (CredentialResult, error) {
		return a.ManageCredentials(req, CredentialChange{Action: action, CurrentPassword: pw})
	}
	if got, err := call(RegenerateAPIToken, "wrong"); !errors.Is(err, ErrCredentialPassword) || got.Token != "" {
		t.Fatal("wrong password issued a token")
	}
	rotated, err := call(RegenerateAPIToken, creds.Password)
	if err != nil || rotated.Token == "" || rotated.Token == creds.APIToken || a.sessionFromRequest(req) == nil || a.sessionFromRequest(other) == nil {
		t.Fatal("rotation failed or invalidated a session", err)
	}
	if _, ok, _ := a.tokenIdentity(creds.APIToken); ok {
		t.Fatal("old API token still valid")
	}
	if _, ok, _ := a.tokenIdentity(rotated.Token); !ok {
		t.Fatal("replacement API token is not valid")
	}
	username := "new-admin"
	password := "new example password"
	change := CredentialChange{Action: UpdateSignIn, Username: &username, CurrentPassword: creds.Password, NewPassword: password}
	got, err := a.ManageCredentials(req, change)
	if err != nil || !got.SignedOut || a.sessionFromRequest(req) != nil || a.sessionFromRequest(other) != nil {
		t.Fatal("sign-in update didn't revoke all sessions", err)
	}
	<-ctx.Done()
	if _, err := a.newSession(oldLogin, RoleOwner); !errors.Is(err, errLoginChanged) {
		t.Fatal("in-flight authentication could create an old-login session", err)
	}
	if user, ok, _ := a.tokenIdentity(rotated.Token); !ok || user != username {
		t.Fatal("sign-in update did not preserve the API token with its new identity")
	}
	if _, err := a.ManageCredentials(req, change); !errors.Is(err, ErrCredentialSession) {
		t.Fatal("revoked session still authorized a change")
	}
	restarted, _, _, err := NewWithCredentials(Config{}, dir)
	if err != nil || !restarted.login.verify(username, password) || restarted.login.verify(creds.User, creds.Password) {
		t.Fatal("new sign-in did not persist", err)
	}
	if _, ok, _ := restarted.tokenIdentity(rotated.Token); !ok {
		t.Fatal("rotated token did not persist")
	}
}

func TestCredentialOwnershipAndUnavailableState(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	_, base, path, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{User: "deployment-user", Password: "synthetic-deployment-password"}
	a, _, _, err := NewWithCredentials(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.CredentialFields() != (ManagedFields{APIToken: true}) {
		t.Fatal("explicit overrides must lock just their two fields")
	}
	req, _ := useCredentialSession(t, a)
	name := "attempted-change"
	_, err = a.ManageCredentials(req, CredentialChange{Action: UpdateSignIn, CurrentPassword: cfg.Password, Username: &name})
	if !errors.Is(err, ErrCredentialManaged) {
		t.Fatal("could change locked username", err)
	}
	got, err := a.ManageCredentials(req, CredentialChange{Action: RegenerateAPIToken, CurrentPassword: cfg.Password})
	if err != nil || got.Token == "" {
		t.Fatal("could not rotate independently managed token", err)
	}
	disk := storedAt(t, dir)
	restarted, _, _, err := NewWithCredentials(Config{}, dir)
	if err != nil || disk.User != base.User || !restarted.login.verify(base.User, base.Password) || string(disk.APIToken) != string(hashToken(got.Token)) {
		t.Fatal("rotation overwrote startup-only values in the file")
	}
	locked, _, _, err := NewWithCredentials(Config{APIToken: "synthetic-external-token"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if locked.CredentialFields() != (ManagedFields{Username: true, Password: true}) {
		t.Fatal("token override must lock just the token")
	}
	lockedReq, _ := useCredentialSession(t, locked)
	for _, action := range []CredentialAction{RegenerateAPIToken} {
		if res, err := locked.ManageCredentials(lockedReq, CredentialChange{Action: action, CurrentPassword: base.Password}); !errors.Is(err, ErrCredentialManaged) || res.Token != "" {
			t.Fatal("external token became mutable", err)
		}
	}
	// With everything set at start only the metrics key is left to manage.
	external := Config{User: "external", Password: "external", APIToken: "external"}
	fixed, _, _, err := NewWithCredentials(external, dir)
	if err != nil || fixed.CredentialFields() != (ManagedFields{}) {
		t.Fatal("explicit credentials must all be locked", err)
	}
	fixedReq, _ := useCredentialSession(t, fixed)
	for _, change := range []CredentialChange{{Action: RegenerateAPIToken}, {Action: UpdateSignIn, NewPassword: "a-long-new-password"}} {
		change.CurrentPassword = external.Password
		if _, err := fixed.ManageCredentials(fixedReq, change); !errors.Is(err, ErrCredentialManaged) {
			t.Fatal("a credential set at start became mutable", err)
		}
	}
	key, err := fixed.ManageCredentials(fixedReq, CredentialChange{Action: CreateMetricsKey, CurrentPassword: external.Password})
	if err != nil || key.Token == "" {
		t.Fatal("no metrics key beside credentials set at start", err)
	}
	if after := storedAt(t, dir); after.User != disk.User || string(after.APIToken) != string(disk.APIToken) || string(after.Password.Key) != string(disk.Password.Key) {
		t.Fatal("making a metrics key wrote credentials set at start to the file")
	}
	if fixed, _, _, err = NewWithCredentials(external, dir); err != nil {
		t.Fatal(err)
	}
	if _, _, metrics := fixed.tokenIdentity(key.Token); !metrics {
		t.Fatal("the metrics key did not survive a restart")
	}

	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	for _, action := range []CredentialAction{RegenerateAPIToken, CreateMetricsKey} {
		if res, err := a.ManageCredentials(req, CredentialChange{Action: action, CurrentPassword: cfg.Password}); !errors.Is(err, ErrCredentialUnavailable) || res.Token != "" {
			t.Fatal("unsafe file did not fail closed", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ManageCredentials(req, CredentialChange{Action: RegenerateAPIToken, CurrentPassword: cfg.Password}); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatal("missing file did not fail closed", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("runtime credential change recreated a deleted file")
	}
	if _, ok, _ := a.tokenIdentity(got.Token); !ok {
		t.Fatal("failed publish changed the active token")
	}
}

func TestCredentialReauthenticationSharesLoginRateLimit(t *testing.T) {
	t.Parallel()
	a, _, _, err := NewWithCredentials(Config{}, credentialTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	req, _ := useCredentialSession(t, a)
	for range maxAttempts {
		if !a.allowAttempt(clientIP(req)) {
			t.Fatal("could not fill shared budget")
		}
	}
	if _, err := a.ManageCredentials(req, CredentialChange{Action: RegenerateAPIToken, CurrentPassword: "wrong"}); !errors.Is(err, ErrCredentialRate) {
		t.Fatal("credential reauthentication bypassed the login budget", err)
	}
	ctx := withInfo(context.Background(), requestInfo{method: "bearer", user: "admin"})
	if _, err := a.ManageCredentials(req.WithContext(ctx), CredentialChange{Action: RegenerateAPIToken, CurrentPassword: strings.Repeat("x", 20)}); !errors.Is(err, ErrCredentialSession) {
		t.Fatal("bearer identity admitted to browser settings", err)
	}
}

func TestAnOldHashIsRenewedAtSignIn(t *testing.T) {
	t.Parallel()
	dir := credentialTestDir(t)
	a, creds, path, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	// As Brine 0.39 left it.
	a.delay = 0
	old := passwordHash{Salt: a.login.Salt}
	if old.Key, err = pbkdf2.Key(sha256.New, creds.Password, old.Salt, rounds.OldPassword, passwordKeyLength); err != nil {
		t.Fatal(err)
	}
	if err := a.management.rewrite(func(stored *storedCredentials) error { stored.Password = old; return nil }); err != nil {
		t.Fatal(err)
	}
	a.login.passwordHash = old
	stored := func() storedCredentials {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		c, err := parseCredentials(data)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := stored()

	if got := doLogin(t, a, creds.User, "wrong", "").StatusCode; got != http.StatusUnauthorized || !bytes.Equal(stored().Password.Key, old.Key) {
		t.Fatal("a wrong password was accepted or stored", got)
	}
	if got := doLogin(t, a, creds.User, creds.Password, "").StatusCode; got != http.StatusSeeOther {
		t.Fatal("the old hash was refused", got)
	}
	after := stored()
	renewed := loginCredential{user: creds.User, passwordHash: after.Password}
	if renewed.iterations(creds.User, creds.Password) != rounds.Password || bytes.Equal(after.Password.Salt, old.Salt) {
		t.Fatal("the hash was not renewed")
	}
	if after.User != before.User || !bytes.Equal(after.APIToken, before.APIToken) {
		t.Fatal("another credential changed")
	}
	if got := doLogin(t, a, creds.User, creds.Password, "").StatusCode; got != http.StatusSeeOther || !bytes.Equal(stored().Password.Key, after.Password.Key) {
		t.Fatal("the renewed hash was refused or renewed again", got)
	}
}

func BenchmarkPasswordHash(b *testing.B) {
	for b.Loop() {
		if _, err := hashPassword("synthetic password"); err != nil {
			b.Fatal(err)
		}
	}
}
