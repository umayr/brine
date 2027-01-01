package main

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
)

// fixtureProviderServers are fake Vault and Infisical servers whose own
// credentials are fixed, so the Settings form can add a connection against
// them. They answer the probe and nothing else: the fixture never acquires a
// value.
type fixtureProviderServers struct {
	vault     *httptest.Server
	infisical *httptest.Server
}

const fixtureVaultToken = "fixture-vault-token"

func newFixtureProviderServers() *fixtureProviderServers {
	vault := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/auth/token/lookup-self" && r.Header.Get("X-Vault-Token") == fixtureVaultToken {
			_, _ = io.WriteString(w, `{"data":{}}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	infisical := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/universal-auth/login" && strings.Contains(r.Header.Get("Content-Type"), "json") {
			_, _ = io.WriteString(w, `{"accessToken":"fixture-access"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	return &fixtureProviderServers{vault: vault, infisical: infisical}
}

func (f *fixtureProviderServers) close() {
	f.vault.Close()
	f.infisical.Close()
}

func fixtureCAPem(s *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
}

// config is what the browser test reads to fill the form: the addresses, the
// authorities to paste, and the fixed credential.
func (f *fixtureProviderServers) config() map[string]any {
	return map[string]any{
		"vault":     map[string]string{"url": f.vault.URL, "ca": fixtureCAPem(f.vault), "token": fixtureVaultToken},
		"infisical": map[string]string{"url": f.infisical.URL, "ca": fixtureCAPem(f.infisical), "client_id": "fixture-client", "client_secret": "fixture-secret"},
	}
}
