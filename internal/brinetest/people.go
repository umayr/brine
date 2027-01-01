package brinetest

import (
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
)

// People has people of a provider of the fixture's own, on this machine, sign
// in to the Brine at address: a browser with the cookie fixture-person signs in
// there as that person. list is the people file, given the provider's issuer.
// dir is where it is kept.
func People(authn *auth.Authenticator, dir, address string, list func(issuer string) string) error {
	provider := oidctest.New(provided{})
	provider.SignIn = func(r *http.Request) {
		cookie, err := r.Cookie("fixture-person")
		if err != nil {
			return
		}
		sub := cookie.Value
		provider.Claims = func(c map[string]any) { c["sub"] = sub }
		provider.UserInfo = map[string]any{"sub": sub, "preferred_username": sub, "name": "Eli", "email": "eli@example.com", "email_verified": true}
	}
	secret := filepath.Join(dir, "client-secret")
	for path, text := range map[string]string{filepath.Join(dir, "people.json"): list(provider.URL), secret: oidctest.ClientSecret} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			return err
		}
	}
	if err := authn.EnablePeople(dir); err != nil {
		return err
	}
	return authn.EnableOIDC(auth.OIDCConfig{PublicURL: address, Issuer: provider.URL, ClientID: oidctest.ClientID, ClientSecretFile: secret})
}

// provided is what the fake provider asks of a test.
type provided struct{}

func (provided) Helper()                           {}
func (provided) Error(args ...any)                 { log.Print(args...) }
func (provided) Fatal(args ...any)                 { log.Fatal(args...) }
func (provided) Fatalf(format string, args ...any) { log.Fatalf(format, args...) }
func (provided) Cleanup(func())                    {}
