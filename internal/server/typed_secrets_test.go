package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
)

const (
	typedPath = "/stacks/example/managed-secrets/typed"
	// typedMarker is a value an owner types; no part of Brine may keep it.
	typedMarker = "TYPED-marker-value-91ce"
)

type typedFixture struct {
	secretsFixture
	cookie, csrf string
}

func typedServer(t *testing.T) typedFixture {
	t.Helper()
	f := secretsServer(t)
	cookie, csrf := secretsLogin(t, f.s)
	return typedFixture{f, cookie, csrf}
}

func (f typedFixture) revision(t *testing.T) string {
	t.Helper()
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(snapshot.Revision, 10)
}

func (f typedFixture) form(t *testing.T, action, value string) url.Values {
	t.Helper()
	v := url.Values{"_csrf": {f.csrf}, "revision": {f.revision(t)}, "action": {action}, "name": {"db-password"}}
	if action == "save" {
		v.Set("value", value)
	}
	return v
}

func (f typedFixture) post(path string, form url.Values) (int, string, http.Header) {
	w := request(f.s, http.MethodPost, path, form.Encode(), map[string]string{"Cookie": f.cookie, "Content-Type": "application/x-www-form-urlencoded"})
	return w.Code, w.Body.String(), w.Header()
}

func (f typedFixture) save(t *testing.T, value string) string {
	t.Helper()
	code, body, _ := f.post(typedPath, f.form(t, "save", value))
	if code != http.StatusOK {
		t.Fatalf("save: %d %s", code, body)
	}
	return body
}

func (f typedFixture) entry(t *testing.T) (secretfiles.Binding, bool) {
	t.Helper()
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	b, ok := snapshot.Bindings["db-password"]
	return b, ok
}

func (f typedFixture) sent() []string {
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	return append([]string(nil), f.host.values...)
}

func TestTypedSecretGoesToTheHostAsTyped(t *testing.T) {
	f := typedServer(t)
	// No provider is configured.
	f.s.secrets.Providers = nil
	f.log(t)
	code, body, header := f.post(typedPath, f.form(t, "save", "  one\r\ntwo\r\n"))
	if code != http.StatusOK || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", code, header)
	}
	if got := f.sent(); len(got) != 1 || got[0] != "  one\ntwo\n" {
		t.Fatalf("sent %q", got)
	}
	for _, want := range []string{"Saved db-password", "Plan will show", "It ends in a newline.", "Typed value", "By admin"} {
		if !strings.Contains(body, want) {
			t.Errorf("answer lacks %q: %s", want, body)
		}
	}
	calls := f.log(t)
	if strings.Contains(calls, "plan") || strings.Contains(calls, "apply") {
		t.Fatalf("something was planned or started:\n%s", calls)
	}
	if b, ok := f.entry(t); !ok || !b.Typed() || !b.Confirmed || b.Actor != "admin" || b.Target != secretfiles.LocalTarget || b.UpdatedAt.IsZero() {
		t.Fatalf("entry: %+v", b)
	}
	if body := f.save(t, "trailing "); !strings.Contains(body, "It ends in a space.") {
		t.Error("no word of the space")
	}
	if body := f.save(t, "plain"); strings.Contains(body, "It ends in") {
		t.Error("said of a plain value")
	}
	entries := auditFile(t, f.s)
	for _, want := range []string{`"stack.managed-secrets.type"`, `"example/db-password"`, `"local"`, `"accepted"`} {
		if !strings.Contains(entries, want) {
			t.Errorf("audit lacks %s: %s", want, entries)
		}
	}
}

func TestTypedSecretSize(t *testing.T) {
	f := typedServer(t)
	for name, value := range map[string]string{"empty": "", "too large": strings.Repeat("a", 65537), "far too large": strings.Repeat("\n", 500000)} {
		if code, _, _ := f.post(typedPath, f.form(t, "save", value)); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("sent %d values", len(got))
	}
	for _, value := range []string{"a", strings.Repeat("%", 65536), strings.Repeat("\r\n", 65536)} {
		f.save(t, value)
	}
}

func TestTypedSecretDenials(t *testing.T) {
	f := typedServer(t)
	f.log(t)
	send := func(query string, form url.Values, headers map[string]string) int {
		headers["Content-Type"] = "application/x-www-form-urlencoded"
		w := request(f.s, http.MethodPost, typedPath+query, form.Encode(), headers)
		if strings.Contains(w.Body.String(), typedMarker) {
			t.Fatalf("the answer repeats the value: %s", w.Body)
		}
		return w.Code
	}
	good := f.form(t, "save", typedMarker)
	without := func(key string) url.Values {
		v := url.Values{}
		for k, values := range good {
			if k != key {
				v[k] = values
			}
		}
		return v
	}
	with := func(key string, values ...string) url.Values {
		v := without(key)
		v[key] = values
		return v
	}
	session := func() map[string]string { return map[string]string{"Cookie": f.cookie} }
	for name, code := range map[string]int{
		"no CSRF":       send("", without("_csrf"), session()),
		"wrong CSRF":    send("", with("_csrf", "no"), session()),
		"no session":    send("", good, map[string]string{}),
		"bearer":        send("", good, map[string]string{"Authorization": "Bearer fixture-token"}),
		"query":         send("?value="+typedMarker, good, session()),
		"extra field":   send("", with("extra", "1"), session()),
		"two values":    send("", with("value", typedMarker, typedMarker), session()),
		"no revision":   send("", without("revision"), session()),
		"old revision":  send("", with("revision", "7"), session()),
		"bad name":      send("", with("name", "../x"), session()),
		"bad action":    send("", with("action", "read"), session()),
		"not granted":   send("", with("name", "other"), session()),
		"remove absent": send("", with("action", "remove"), session()),
	} {
		if code < 300 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if calls := f.log(t); strings.Contains(calls, "secrets write") {
		t.Fatalf("written:\n%s", calls)
	}
	if _, ok := f.entry(t); ok {
		t.Fatal("recorded")
	}
}

// A refusal before the write leaves the name as it was; no answer leaves it
// typed and unconfirmed, which nothing runs on and no binding overwrites.
func TestTypedSecretOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(*secretHost)
		status  int
		words   string
		written int
		unknown bool
	}{
		"external file":    {func(h *secretHost) { h.external = true }, http.StatusConflict, "did not write", 0, false},
		"refused external": {func(h *secretHost) { h.refuseWrite = true }, http.StatusConflict, "did not write", 1, false},
		"busy":             {func(h *secretHost) { h.refusal = "stack_busy" }, http.StatusConflict, "Nothing was written", 6, false},
		"unavailable":      {func(h *secretHost) { h.refusal = "secret_file_unavailable" }, http.StatusBadGateway, "Not known whether", 1, true},
		"no answer":        {func(h *secretHost) { h.writeErr = errors.New("lost " + typedMarker) }, http.StatusBadGateway, "Not known whether", 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := typedServer(t)
			logs := captureLog(t)
			f.bind(t)
			c.set(f.host)
			code, body, header := f.post(typedPath, f.form(t, "save", typedMarker))
			if code != c.status || !strings.Contains(body, c.words) || strings.Contains(body, typedMarker) || strings.Contains(body, "Saved ") {
				t.Fatalf("%d %s", code, body)
			}
			if header.Get("Cache-Control") != "no-store" || strings.Contains(logs.String()+auditFile(t, f.s), typedMarker) {
				t.Fatal("kept or cacheable")
			}
			if got := f.sent(); len(got) != c.written {
				t.Fatalf("sent %d times", len(got))
			}
			b, _ := f.entry(t)
			if c.unknown {
				if !b.Typed() || b.Confirmed {
					t.Fatalf("entry: %+v", b)
				}
				f.host.refusal, f.host.writeErr = "", nil
				f.log(t)
				result := f.webhook(t, "deploy", "req_unknown")
				if calls := f.log(t); result.Status == "completed" || strings.Contains(calls, "apply") || strings.Contains(calls, "secrets write") {
					t.Fatalf("%+v\n%s", result, calls)
				}
			} else if b.Kind != secrets.KindVault || b.Path != "app/db" {
				t.Fatalf("the binding is gone: %+v", b)
			}
		})
	}
}

// Nothing writes over or removes a typed file, and nothing runs on one that is
// not as it was left.
func TestTypedSecretSurvivesOperations(t *testing.T) {
	f := typedServer(t)
	f.s.secrets.Providers = nil
	logs := captureLog(t)
	f.save(t, typedMarker)
	f.log(t)
	for _, action := range []string{"plan", "deploy", "start", "restart"} {
		result := f.webhook(t, action, "req_typed_"+action)
		calls := f.log(t)
		if result.Status != "completed" || strings.Contains(calls, "secrets write") || strings.Contains(calls, "secrets remove") {
			t.Fatalf("%s: %+v\n%s", action, result, calls)
		}
	}
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); strings.Contains(calls, "secrets write") || strings.Contains(calls, "secrets remove") {
		t.Fatalf("after a restart:\n%s", calls)
	}
	for name, c := range map[string]struct {
		status   string
		external bool
		words    string
	}{
		"missing":                    {"missing", false, "db-password (file missing; type it again)"},
		"owner":                      {"owner_mismatch", false, "db-password (file owner_mismatch; type it again)"},
		"mode":                       {"mode_mismatch", false, "db-password (file mode_mismatch; type it again)"},
		"replaced by another writer": {"present", true, "external file"},
		"unchecked":                  {"unavailable", false, "status unknown"},
	} {
		f.host.fileStatus, f.host.external = c.status, c.external
		for _, verb := range []string{"plan", "up", "start", "restart"} {
			_, body := operate(t, f.s, verb)
			calls := f.log(t)
			if !strings.Contains(body, c.words) || strings.Contains(calls, "apply") || strings.Contains(calls, "plan up") || strings.Contains(calls, "secrets write") {
				t.Fatalf("%s %s: %s\n%s", name, verb, body, calls)
			}
		}
	}
	// At boot it is reported once and not tried again.
	f.host.fileStatus, f.host.external = "missing", false
	logs.Reset()
	f.log(t)
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); strings.Count(calls, "secrets requirements") != 1 {
		t.Fatalf("boot:\n%s", calls)
	}
}

// A moved stack's typed value is typed for the host it left.
func TestTypedSecretIsOfOneTarget(t *testing.T) {
	f := typedServer(t)
	f.log(t)
	if err := f.s.secrets.Type(context.Background(), "example", secretfiles.RemoteTarget("elsewhere"), "db-password", 0, "admin",
		[]secretfiles.Requirement{{Name: "db-password", UID: 7, GID: 8, Mode: "0440"}}, stubWriter{}, []byte("x")); err != nil {
		t.Fatal(err)
	}
	result := f.webhook(t, "deploy", "req_moved")
	if calls := f.log(t); result.Status == "completed" || strings.Contains(calls, "apply") || strings.Contains(calls, "secrets write") {
		t.Fatalf("%+v\n%s", result, calls)
	}
	panel := request(f.s, http.MethodGet, "/web/stacks/example/managed-secrets", "", map[string]string{"Cookie": f.cookie}).Body.String()
	if !strings.Contains(panel, "Typed for another host. Type it again for this host.") {
		t.Fatal(panel)
	}
}

type stubWriter struct{}

func (stubWriter) Write(context.Context, string, secretfiles.Requirement, []byte) error { return nil }
func (stubWriter) Remove(context.Context, string, string) error                         { return nil }
func (stubWriter) Status(context.Context, string, secretfiles.Requirement) (string, bool, error) {
	return "missing", false, nil
}

// Bound and typed are changed explicitly, and removing the typed value removes
// its file at the next operation.
func TestTypedSecretAndBindingHaveOneOwner(t *testing.T) {
	f := typedServer(t)
	f.bind(t)
	f.save(t, "typed")
	if b, _ := f.entry(t); !b.Typed() || b.Path != "" || b.Connection != "" {
		t.Fatalf("both own the name: %+v", b)
	}
	old := func(action string) (int, string) {
		form := url.Values{"_csrf": {f.csrf}, "revision": {f.revision(t)}, "action": {action}, "name": {"db-password"}, "connection": {"vault"}, "vaultPath": {"app/db"}, "property": {"password"}}
		code, body, _ := f.post("/stacks/example/managed-secrets", form)
		return code, body
	}
	for _, action := range []string{"save", "delete"} {
		if code, body := old(action); code != http.StatusConflict {
			t.Fatalf("binding %s over a typed value: %d %s", action, code, body)
		}
	}
	f.log(t)
	if code, body, _ := f.post(typedPath, f.form(t, "remove", "")); code != http.StatusOK {
		t.Fatalf("remove: %d %s", code, body)
	}
	if _, ok := f.entry(t); ok || strings.Contains(f.log(t), "secrets remove") {
		t.Fatal("still recorded, or the host was asked")
	}
	f.webhook(t, "deploy", "req_after_remove")
	if calls := f.log(t); !strings.Contains(calls, "secrets remove db-password") {
		t.Fatalf("file left:\n%s", calls)
	}
	if code, body := old("save"); code != http.StatusSeeOther {
		t.Fatalf("bind again: %d %s", code, body)
	}
}

func TestDeleteRemovesTypedSecretFilesOnlyWhenAsked(t *testing.T) {
	f := typedServer(t)
	f.save(t, "typed")
	f.log(t)
	if w := request(f.s, http.MethodDelete, "/api/stacks/example", `{"remove_containers":true,"remove_secret_files":true}`, bearer); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if calls := f.log(t); !strings.Contains(calls, "secrets remove db-password") {
		t.Fatalf("calls:\n%s", calls)
	}
}

func TestTypedSecretValueIsNowhere(t *testing.T) {
	f := typedServer(t)
	logs := captureLog(t)
	var seen strings.Builder
	seen.WriteString(f.save(t, typedMarker))
	for _, verb := range []string{"plan", "up", "start", "restart", "stop", "down"} {
		_, body := operate(t, f.s, verb)
		seen.WriteString(body)
	}
	for _, path := range []string{"/stacks/example", "/web/stacks/example/managed-secrets", "/web/stacks/example/history", "/activity", "/settings/audit", "/settings/audit/export"} {
		w := request(f.s, http.MethodGet, path, "", map[string]string{"Cookie": f.cookie})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		seen.WriteString(w.Body.String())
	}
	for _, path := range []string{"/api/stacks", "/api/stacks/example", "/api/stacks/example/files"} {
		seen.WriteString(request(f.s, http.MethodGet, path, "", bearer).Body.String())
	}
	for where, text := range map[string]string{"answers": seen.String(), "logs": logs.String(), "audit": auditFile(t, f.s), "data folder": dataDirText(t, f.s.cfg.DataDir)} {
		if form := findEncoded(text, typedMarker); form != "" {
			t.Errorf("%s holds the value as %s", where, form)
		}
	}
}

// Where a second person is needed, typing a value counts as changing what a
// plan reads, as changing a secret binding does.
func TestTypingASecretCountsForTheSecondPerson(t *testing.T) {
	for name, typed := range map[string]bool{"nothing typed": false, "typed after the plan": true, "typed before the plan": true} {
		t.Run(name, func(t *testing.T) {
			f := typedServer(t)
			f.save(t, "first")
			// The synthetic host answers a fixed digest of every upload, which the
			// check of the files would never match; bindings are still compared.
			f.s.deploys.Current = nil
			if err := f.st.ChangesDeployed("example", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := f.st.SetApproval("example", true, "admin"); err != nil {
				t.Fatal(err)
			}
			if name == "typed before the plan" {
				f.save(t, "second")
			}
			f.webhook(t, "deploy", "req_approval")
			rec, err := f.s.deploys.Waiting("example")
			if err != nil || rec == nil {
				t.Fatalf("no plan waits: %v", err)
			}
			if name == "typed after the plan" {
				f.save(t, "second")
			}
			f.log(t)
			_, body, _ := f.post("/web/stacks/example/host/apply", url.Values{"_csrf": {f.csrf}, "request": {rec.RequestID}})
			applied := strings.Contains(f.log(t), "apply up")
			if applied == typed {
				t.Fatalf("applied %v: %s", applied, body)
			}
		})
	}
}

// While a stack is held its host evaluates none of its source for a secret file.
// Brine finds what it needs without the network and the variables' values, because
// a typed value has to be there before a person can plan the stack. What runs gets
// its files again by what was last deployed.
func TestHeldStacksSecretsAskTheHostNothing(t *testing.T) {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f := typedServer(t)
	f.bind(t)
	if result := f.webhook(t, "deploy", "req_first"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	schema, err := os.ReadFile("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.st.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.st.SourceDigest("example")
	if err != nil {
		t.Fatal(err)
	}
	const recipe = `amends "dill.pkl"
config {
  name = "example"
  engine = "docker"
  secrets { new { name = "db-password" } }
  services { ["web"] { image = "busybox"; secrets { new { name = "db-password"; target = "/run/secrets/db"; uid = 7; gid = 8; mode = 288 } } } }
}
`
	if err := errors.Join(f.st.MarkAgentSource("example", before), f.st.WriteFile("example", "dill.pkl", string(schema)), f.st.WriteFile("example", st.EffectiveEntrypoint(), recipe)); err != nil {
		t.Fatal(err)
	}
	f.runner.InProcess = &host.ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
	f.log(t)

	f.s.rewriteSecrets(t.Context())
	if calls := f.log(t); calls != "secrets write db-password" {
		t.Errorf("at startup:\n%s", calls)
	}
	panel := request(f.s, http.MethodGet, "/web/stacks/example/managed-secrets", "", map[string]string{"Cookie": f.cookie})
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), "db-password") {
		t.Errorf("the panel: %d %s", panel.Code, panel.Body)
	}
	if calls := f.log(t); strings.Contains(calls, "requirements") {
		t.Errorf("the panel:\n%s", calls)
	}
	f.save(t, "typed")
	if calls := f.log(t); strings.Contains(calls, "requirements") || !strings.Contains(calls, "secrets write db-password") {
		t.Errorf("a typed value:\n%s", calls)
	}
}
