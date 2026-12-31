package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
)

// seedPeople lists the people of a provider: one with every stack, two with
// none, and an owner.
func seedPeople(authn *auth.Authenticator, dir, address string) error {
	// A provider of the fixture's own, on this machine. A browser with the
	// cookie fixture-person signs in there as that person.
	provider := oidctest.New(fixtureProvider{})
	provider.SignIn = func(r *http.Request) {
		cookie, err := r.Cookie("fixture-person")
		if err != nil {
			return
		}
		sub := cookie.Value
		provider.Claims = func(c map[string]any) { c["sub"] = sub }
		provider.UserInfo = map[string]any{"sub": sub, "preferred_username": sub, "name": "Eli", "email": "eli@example.com", "email_verified": true}
	}
	peopleIssuer := provider.URL
	people := `{"people": [
		{"handle": "sso:maya", "issuer": "` + peopleIssuer + `", "sub": "maya", "name": "Maya", "email": "maya@example.com", "email_verified": true, "role": "deployer", "had": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:sam", "issuer": "` + peopleIssuer + `", "sub": "sam", "name": "Sam", "email": "sam@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:eli", "issuer": "` + peopleIssuer + `", "sub": "eli", "name": "Eli", "email": "eli@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:ola", "issuer": "` + peopleIssuer + `", "sub": "ola", "name": "Ola", "email": "ola@example.com", "email_verified": true, "role": "owner", "had": true, "seen": "2026-01-02T03:04:05Z"}
	], "tokens": []}`
	secret := filepath.Join(dir, "client-secret")
	for path, text := range map[string]string{filepath.Join(dir, "people.json"): people, secret: oidctest.ClientSecret} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			return err
		}
	}
	if err := authn.EnablePeople(dir); err != nil {
		return err
	}
	return authn.EnableOIDC(auth.OIDCConfig{PublicURL: address, Issuer: peopleIssuer, ClientID: oidctest.ClientID, ClientSecretFile: secret})
}

// fixtureProvider is what the fake provider asks of a test.
type fixtureProvider struct{}

func (fixtureProvider) Helper()                           {}
func (fixtureProvider) Error(args ...any)                 { log.Print(args...) }
func (fixtureProvider) Fatal(args ...any)                 { log.Fatal(args...) }
func (fixtureProvider) Fatalf(format string, args ...any) { log.Fatalf(format, args...) }
func (fixtureProvider) Cleanup(func())                    {}
