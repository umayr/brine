//go:build linux

package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"testing"
	"time"
)

// Run only in the fresh Infisical network namespace provisioned by the
// disposable test harness. No configurable address, existing credentials, or
// response bodies in diagnostics. The TLS terminator forwards to the real app.
func TestDisposableInfisical(t *testing.T) {
	setup := os.Getenv("BRINE_DISPOSABLE_INFISICAL_SETUP")
	if setup == "" {
		t.Skip("requires disposable, uninitialized Infisical namespace")
	}
	const base = "http://127.0.0.1:8080"
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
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
	defer srv.Close()
	dir := t.TempDir()
	registry := tlsRegistry(t, srv, Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{"fixture": {Infisical: &InfisicalConfig{Endpoint: srv.URL, ProjectID: pid, Environment: "dev", Folder: "/", ClientIDFile: writeFixture(t, dir, "id", cid), ClientSecretFile: writeFixture(t, dir, "secret", cs)}}}})
	sel := Selector{Version: SchemaVersion, Connection: "fixture", Infisical: &InfisicalSelector{Folder: "/", Key: "BRINE_FIXTURE", Revision: 1}}
	assertAcquisition(t, registry, context.Background(), sel, value, nil)
	// A revision-1 read against a single-version provider cannot establish
	// that a pinned consumer survives rotation. Change the real upstream value.
	rotated := fresh()
	send(http.MethodPatch, "/api/v4/secrets/BRINE_FIXTURE", map[string]string{"environment": "dev", "projectId": pid, "secretPath": "/", "secretValue": rotated})
	sel.Infisical.Revision = 0
	assertAcquisition(t, registry, context.Background(), sel, rotated, nil)
	sel.Infisical.Revision = 2
	assertAcquisition(t, registry, context.Background(), sel, rotated, nil)
	sel.Infisical.Revision = 1
	assertAcquisition(t, registry, context.Background(), sel, value, nil)
	t.Log("real rotation: latest and revision 2 return new value; revision 1 retains original")
	sel.Infisical.Key = "BRINE_MISSING"
	assertAcquisition(t, registry, context.Background(), sel, "", ErrNotFound)
	post("/api/v1/auth/universal-auth/identities/"+iid+"/client-secrets/"+field(issued, "clientSecretData", "id")+"/revoke", map[string]any{})
	sel.Infisical.Key = "BRINE_FIXTURE"
	assertAcquisition(t, registry, context.Background(), sel, "", ErrDenied)
}
