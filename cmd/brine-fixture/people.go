package main

import (
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
)

const peopleIssuer = "https://auth.example.com"

// seedPeople lists three people of a provider that nothing asks: one with every
// stack, one with none, and an owner.
func seedPeople(authn *auth.Authenticator, dir, address string) error {
	people := `{"people": [
		{"handle": "sso:maya", "issuer": "` + peopleIssuer + `", "sub": "maya", "name": "Maya", "email": "maya@example.com", "email_verified": true, "role": "deployer", "had": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:sam", "issuer": "` + peopleIssuer + `", "sub": "sam", "name": "Sam", "email": "sam@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:ola", "issuer": "` + peopleIssuer + `", "sub": "ola", "name": "Ola", "email": "ola@example.com", "email_verified": true, "role": "owner", "had": true, "seen": "2026-01-02T03:04:05Z"}
	], "tokens": []}`
	secret := filepath.Join(dir, "client-secret")
	for path, text := range map[string]string{filepath.Join(dir, "people.json"): people, secret: "fixture-only-not-a-secret"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			return err
		}
	}
	if err := authn.EnablePeople(dir); err != nil {
		return err
	}
	return authn.EnableOIDC(auth.OIDCConfig{PublicURL: address, Issuer: peopleIssuer, ClientID: "brine", ClientSecretFile: secret})
}
