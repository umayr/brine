package main

import (
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
)

// seedPeople lists the people of a provider: one with every stack, two with
// none, and an owner.
func seedPeople(authn *auth.Authenticator, dir, address string) error {
	return brinetest.People(authn, dir, address, func(issuer string) string {
		return `{"people": [
		{"handle": "sso:maya", "issuer": "` + issuer + `", "sub": "maya", "name": "Maya", "email": "maya@example.com", "email_verified": true, "role": "deployer", "had": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:sam", "issuer": "` + issuer + `", "sub": "sam", "name": "Sam", "email": "sam@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:eli", "issuer": "` + issuer + `", "sub": "eli", "name": "Eli", "email": "eli@example.com", "email_verified": true, "seen": "2026-01-02T03:04:05Z"},
		{"handle": "sso:ola", "issuer": "` + issuer + `", "sub": "ola", "name": "Ola", "email": "ola@example.com", "email_verified": true, "role": "owner", "had": true, "seen": "2026-01-02T03:04:05Z"}
	], "tokens": []}`
	})
}
