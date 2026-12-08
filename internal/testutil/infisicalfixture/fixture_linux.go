//go:build linux

// Package infisicalfixture provisions only a fresh, loopback disposable instance.
package infisicalfixture

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type Fixture struct {
	Endpoint, ProjectID, ClientIDFile, ClientSecretFile, Value string
	Rotate                                                     func() string
	Revoke                                                     func()
}

// Start must run in a fresh test process in the disposable app's network namespace.
// Install the fixture CA before the process's first use of system certificate roots.
func Start(t *testing.T) Fixture {
	t.Helper()
	setup := os.Getenv("BRINE_DISPOSABLE_INFISICAL_SETUP")
	if setup == "" {
		t.Fatal("disposable Infisical setup token required")
	}
	const base = "http://127.0.0.1:8080"
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	bearer := ""
	send := func(method, route string, body any) map[string]any {
		t.Helper()
		b, e := json.Marshal(body)
		if e != nil {
			t.Fatal("fixture encode")
		}
		req, e := http.NewRequest(method, base+route, bytes.NewReader(b))
		if e != nil {
			t.Fatal("fixture request")
		}
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal("fixture transport")
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			t.Fatalf("fixture %s: HTTP %d", route, res.StatusCode)
		}
		var out map[string]any
		if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil {
			t.Fatal("fixture invalid response")
		}
		return out
	}
	post := func(route string, body any) map[string]any { return send(http.MethodPost, route, body) }
	field := func(v map[string]any, keys ...string) string {
		t.Helper()
		var x any = v
		for _, k := range keys {
			m, _ := x.(map[string]any)
			x = m[k]
		}
		s, _ := x.(string)
		if s == "" {
			t.Fatalf("missing response field %v", keys)
		}
		return s
	}
	fresh := func() string {
		var b [16]byte
		if _, e := rand.Read(b[:]); e != nil {
			t.Fatal(e)
		}
		return hex.EncodeToString(b[:])
	}
	boot := post("/api/v1/admin/bootstrap", map[string]string{"email": "fixture@example.invalid", "organization": "Brine Qualification", "password": fresh() + "Aa1!", "setupToken": setup})
	bearer = field(boot, "identity", "credentials", "token")
	org := field(boot, "organization", "id")
	project := post("/api/v1/projects", map[string]string{"projectName": "Brine Fixture", "type": "secret-manager"})
	pid := field(project, "project", "id")
	value := fresh()
	post("/api/v4/secrets/BRINE_FIXTURE", map[string]string{"environment": "dev", "projectId": pid, "secretPath": "/", "secretValue": value})
	identity := post("/api/v1/identities", map[string]string{"name": "brine-fixture-reader", "organizationId": org, "role": "no-access"})
	iid := field(identity, "identity", "id")
	post("/api/v1/projects/"+pid+"/memberships/identities/"+iid, map[string]any{"role": "viewer"})
	auth := post("/api/v1/auth/universal-auth/identities/"+iid, map[string]any{})
	cid := field(auth, "identityUniversalAuth", "clientId")
	issued := post("/api/v1/auth/universal-auth/identities/"+iid+"/client-secrets", map[string]any{"ttl": 600})
	cs := field(issued, "clientSecret")
	upstream, _ := url.Parse(base)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	srv := httptest.NewTLSServer(proxy)

	t.Cleanup(srv.Close)
	dir := t.TempDir()
	private := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal("write fixture file")
		}
		return path
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	t.Setenv("SSL_CERT_FILE", private("ca.pem", string(cert)))
	return Fixture{Endpoint: srv.URL, ProjectID: pid, ClientIDFile: private("id", cid), ClientSecretFile: private("secret", cs), Value: value,
		Rotate: func() string {
			rotated := fresh()
			send(http.MethodPatch, "/api/v4/secrets/BRINE_FIXTURE", map[string]string{"environment": "dev", "projectId": pid, "secretPath": "/", "secretValue": rotated})
			return rotated
		},
		Revoke: func() {
			post("/api/v1/auth/universal-auth/identities/"+iid+"/client-secrets/"+field(issued, "clientSecretData", "id")+"/revoke", map[string]any{})
		},
	}
}
