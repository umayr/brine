package config

import (
	"strings"
	"testing"
)

func TestSecretVariablesInARecipe(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	recipe := func(body string) string {
		return body + "} }\nname = \"demo\"\nsecrets { \"a\"; \"b\" }\nlocal x = new Dynamic { y {"
	}
	svc, err := pklService(t, recipe(`environment { ["OTHER"] = "1" }; secrets { ["a"] { variable = "APP_PASSWORD" }; ["b"] {} }`))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Secrets[0].Variable != "APP_PASSWORD" || svc.Secrets[1].Variable != "" || !HasSecretVariables(svc.Secrets) {
		t.Fatalf("%+v", svc.Secrets)
	}
	for body, want := range map[string]string{
		`secrets { ["a"] { variable = "V" }; ["b"] { variable = "V" } }`:    "Two secrets set the variable V.",
		`environment { ["V"] = "1" }; secrets { ["a"] { variable = "V" } }`: "The variable V is set by a secret and by environment.",
		`secrets { ["a"] { variable = "A=B" } }`:                            "variable",
		`secrets { ["a"] { variable = "" } }`:                               "variable",
	} {
		if _, err := pklService(t, recipe(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// The values are what a release without variables made: a secret without one
// must keep the hash that running containers carry.
func TestSecretHashWithoutAVariableIsUnchanged(t *testing.T) {
	t.Parallel()
	svc := secretFixture().Services["app"]
	refs := []ResolvedSecret{{Name: "db", Source: "file", Revision: "f1", Target: "/run/secrets/db", UID: 1000, GID: 1000, Mode: 256}}
	got, err := SecretServiceConfigHash("demo", "app", svc, SecretFileTarget, refs)
	if err != nil {
		t.Fatal(err)
	}
	if got != "7c5549781035160c8cfb8fa522acccd94fd970786de82570d92139d5cf84f001" {
		t.Fatal("hash changed:", got)
	}
	named := *svc
	named.Secrets = []SecretGrant{svc.Secrets[0]}
	named.Secrets[0].Variable, refs[0].Variable = "PASSWORD", "PASSWORD"
	with, err := SecretServiceConfigHash("demo", "app", &named, SecretFileTarget, refs)
	if err != nil || with == got {
		t.Fatal("a variable must change the hash:", err)
	}
	refs[0].Variable = "OTHER"
	if _, err := SecretServiceConfigHash("demo", "app", &named, SecretFileTarget, refs); err == nil {
		t.Fatal("a resolved variable that the grant does not name was accepted")
	}
}
