package server

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/audit"
)

// The risky actions leave entries that name who did what, where and on which
// source, and the log holds none of the credentials or secret values that went
// through them: not a planted value in a body, a query or a header, not the
// sign-in password, the API token, a session or CSRF token, a webhook signing
// secret or a managed secret's value, in plain text or encoded.
func TestAuditRecordsActionsWithoutSecrets(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	cookie, csrf := secretsLogin(t, f.s)
	session := map[string]string{"Cookie": cookie, "X-CSRF-Token": csrf, "Content-Type": "application/x-www-form-urlencoded"}
	planted := []string{sentinel, "fixture-token", "fixture-only-password", csrf, strings.TrimPrefix(cookie, "brine_session=")}
	plant := func(n string) string {
		v := "planted-audit-" + n + "-c0ffee"
		planted = append(planted, v)
		return v
	}

	// Lifecycle of a stack with a managed secret, through Brine's own agent.
	for _, verb := range []string{"plan", "up", "stop", "start", "restart", "down"} {
		if code, body := operate(t, f.s, verb); code != http.StatusOK {
			t.Fatalf("%s: %d %s", verb, code, body)
		}
	}
	// Sign-in and credential changes carry passwords in the body.
	request(f.s, http.MethodPost, "/login", "user=admin&password="+plant("login"), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	request(f.s, http.MethodPost, "/settings/general", url.Values{"_csrf": {csrf}, "action": {"update"}, "current_password": {plant("current")}, "new_password": {plant("new")}}.Encode(), session)
	request(f.s, http.MethodPost, "/variables", url.Values{"_csrf": {csrf}, "action": {"save"}, "name": {"SYNTHETIC_VAR"}, "value": {plant("variable")}}.Encode(), session)
	request(f.s, http.MethodPost, "/stacks/local/example/managed-secrets", url.Values{"_csrf": {csrf}, "revision": {"1"}, "action": {"save"}, "name": {"api-token"}, "connection": {"vault"}, "vaultPath": {"app/" + plant("binding")}, "property": {"token"}}.Encode(), session)
	// A webhook endpoint's signing secret is shown once, in the answer.
	created := request(f.s, http.MethodPost, "/api/webhooks/endpoints", `{"name":"audit","url":"https://hooks.example.test/a","events":["stack.created"],"enabled":true}`, map[string]string{"Cookie": cookie, "X-CSRF-Token": csrf, "Content-Type": "application/json"})
	var answer struct{ Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &answer); err != nil || answer.Secret == "" {
		t.Fatalf("endpoint: %d %s", created.Code, created.Body)
	}
	planted = append(planted, answer.Secret)
	// The query, beyond the host and the options, and the credentials in headers.
	request(f.s, http.MethodPost, "/api/containers/abc/stop?host=h1&emergency=true&token="+plant("query"), "", bearer)
	request(f.s, http.MethodDelete, "/api/images/sha256:def?host=h1&force=true&password="+plant("query2"), "", bearer)
	request(f.s, http.MethodPost, "/api/stacks/local/example/up", "", map[string]string{"Authorization": "Bearer " + plant("token")})
	request(f.s, http.MethodPost, "/api/stacks/local/example/up", "", map[string]string{"Authorization": "Bearer brk1_" + strings.Repeat("A", 43)})
	planted = append(planted, "brk1_"+strings.Repeat("A", 43))

	log := auditFile(t, f.s)
	for _, v := range planted {
		for _, form := range []string{v, base64.StdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v)), hex.EncodeToString([]byte(v))} {
			if strings.Contains(log, form) {
				t.Errorf("the audit log holds %q", form)
			}
		}
	}

	// Each deploy's result names the actor, the host, the stack and the source
	// revision. The entry written before it runs names the actor and the stack:
	// the host and revision are not known yet.
	page, err := f.s.audit.Read("", 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range page.Entries {
		if !strings.HasPrefix(e.Action, "stack.") || e.Stack != "example" || e.Result == audit.ResultRefused || e.Action == "stack.managed-secrets.bind" {
			continue
		}
		if e.Actor != "admin" || e.Via != "bearer" {
			t.Errorf("%s %s: actor %q via %q", e.Action, e.Result, e.Actor, e.Via)
		}
		if e.Result == audit.ResultStarted {
			continue
		}
		seen[e.Action] = true
		// The revision is the digest the host reports for what it was sent.
		if e.Host != "local" || !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(e.Revision) {
			t.Errorf("%s %s: actor %q via %q host %q revision %q", e.Action, e.Result, e.Actor, e.Via, e.Host, e.Revision)
		}
	}
	for _, action := range []string{"stack.deploy", "stack.stop", "stack.start", "stack.restart", "stack.down"} {
		if !seen[action] {
			t.Errorf("no %s entry for the stack: %v", action, seen)
		}
	}
	// An emergency stop and a forced removal by the owner's token say so.
	var emergency, force bool
	for _, e := range page.Entries {
		emergency = emergency || (e.Action == "container.stop" && e.Via == "bearer" && e.Host == "h1" && strings.Join(e.Options, ",") == "emergency")
		force = force || (e.Action == "image.remove" && e.Via == "bearer" && e.Host == "h1" && strings.Join(e.Options, ",") == "force")
	}
	if !emergency || !force {
		t.Errorf("emergency %v force %v in:\n%s", emergency, force, log)
	}
}
