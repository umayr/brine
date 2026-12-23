package secretproviders

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The policy files docs/secrets.md shows are ones Brine starts with.
func TestDocumentedPoliciesLoad(t *testing.T) {
	doc, err := os.ReadFile("../../docs/secrets.md")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, block := range regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(string(doc), -1) {
		p, err := Open(write(t, 0600, block[1]))
		if err != nil {
			t.Fatalf("%v:\n%s", err, block[1])
		}
		for _, c := range p.ManagedConnections() {
			// Every field was read: a misspelt one would have been refused, and
			// a missing one shows here.
			if strings.Contains(c.Scope, "//") || strings.HasSuffix(c.Scope, "/ ") || c.Endpoint == "" {
				t.Errorf("incomplete connection: %+v", c)
			}
			kinds = append(kinds, c.Kind)
		}
	}
	if strings.Join(kinds, ",") != "Vault KV v2,Infisical" {
		t.Fatalf("documented policies: %v", kinds)
	}
}

// The startup error names the field or rule, and nothing the file holds.
func TestRefusedPolicySaysWhy(t *testing.T) {
	policy := func(connection string) string {
		return `{"version":1,"providers":{"version":1,"connections":{"sentinel-name":` + connection + `}}}`
	}
	vault := func(endpoint, token string) string {
		return policy(`{"vault":{"endpoint":"` + endpoint + `","mount":"kv","pathPrefix":"app","tokenFile":{"path":"` + token + `"}}}`)
	}
	for name, tc := range map[string]struct {
		mode       os.FileMode
		body, want string
	}{
		"mode":           {0640, `{}`, "no group or other permissions"},
		"version":        {0600, `{"version":2}`, "needs version 1"},
		"inner version":  {0600, `{"version":1,"providers":{}}`, "providers.version must be 1"},
		"syntax":         {0600, `{"version":1,sentinel}`, "not valid JSON at byte"},
		"type":           {0600, `{"version":"sentinel"}`, "wrong type"},
		"unknown field":  {0600, `{"version":1,"extra":"sentinel"}`, `unknown field "extra"`},
		"pasted field":   {0600, `{"version":1,"hvs.sentinel9":1}`, "not in the documented form"},
		"two kinds":      {0600, policy(`{}`), "exactly one of vault, infisical and files"},
		"plain HTTP":     {0600, vault("http://sentinel.invalid", "/t"), "providers.connections.<name>.vault.endpoint must be an https://"},
		"relative token": {0600, vault("https://sentinel.invalid", "sentinel"), "vault.tokenFile.path must be a clean absolute path"},
	} {
		_, err := Open(write(t, tc.mode, tc.body))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sentinel") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
