package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
)

// seedPeople lists three people of a provider of the fixture's own: one with
// every stack, one with none, and an owner. Whoever signs in through it is the
// one with none, so an owner can give them a level and they can use it.
func seedPeople(authn *auth.Authenticator, dir, address string) error {
	provider := oidctest.New(noTest{})
	provider.Claims = func(claims map[string]any) { claims["sub"] = "sam" }
	provider.UserInfo = map[string]any{"sub": "sam", "preferred_username": "sam", "name": "Sam", "email": "sam@example.com", "email_verified": true}
	peopleIssuer := provider.URL
	people := `{"people": [
		{"handle": "sso:maya", "issuer": "` + peopleIssuer + `", "sub": "maya", "name": "Maya", "email": "maya@example.com", "email_verified": true, "role": "deployer", "had": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:sam", "issuer": "` + peopleIssuer + `", "sub": "sam", "name": "Sam", "email": "sam@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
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

// noTest is the fixture to a test's provider, which lasts as long as it does.
type noTest struct{}

func (noTest) Helper()                   {}
func (noTest) Cleanup(func())            {}
func (noTest) Error(args ...any)         { log.Print(args...) }
func (noTest) Fatal(args ...any)         { log.Fatal(args...) }
func (noTest) Fatalf(f string, a ...any) { log.Fatalf(f, a...) }
