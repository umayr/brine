package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brokerapp"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/dill/dilltest"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

const sentinel = "SENTINEL-managed-value-7f3a"

type fakeProviders struct{ err error }

func (p *fakeProviders) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	if p.err != nil {
		return secrets.Value{}, p.err
	}
	return secrets.NewValue([]byte(sentinel))
}
func (p *fakeProviders) ManagedConnections() []brokerapp.Connection {
	return []brokerapp.Connection{{ID: "vault", Kind: "Vault KV v2"}}
}

// secretDill records argv and stdin separately, and can refuse writes.
const secretDill = "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.calls\"\n" + dilltest.Operation + `
if [ -f "$0.deny" ]; then
case " $* " in
' operation '*) printf '{"version":"dill.operation/1","operationId":"op_0123456789abcdef0123456789abcdef","operation":"%s","target":null,"stack":"","outcome":"failed","effects":"none","changesDetected":false,"resources":[],"resourcesTruncated":false,"errors":[{"code":"SECRET_UNAVAILABLE","message":"Secret configuration or source unavailable."}]}\n' "$2"; exit 1 ;;
*' secrets status '*) printf '{"contract":"dill.secrets/1","secrets":[{"name":"api-key","uid":0,"gid":0,"mode":"0400","status":"missing","managed":false}]}\n'; exit 0 ;;
esac
fi
[ "$1" = operation ] && { op_result succeeded complete; exit 0; }
case " $* " in
*' secrets requirements '*|*' secrets status '*)
  printf '{"contract":"dill.secrets/1","secrets":[{"name":"db-password","uid":7,"gid":8,"mode":"0440","status":"present","managed":true}]}\n' ;;
*' secrets write '*)
  if [ -f "$0.refuse" ]; then cat >&2; printf '{"contract":"dill.secrets/1","error":"external"}\n'; exit 1; fi
  cat >> "$0.stdin"; printf '{"contract":"dill.secrets/1","status":"written"}\n' ;;
*' secrets remove '*) printf '{"contract":"dill.secrets/1","status":"removed"}\n' ;;
*' plan --format json '*) printf '{"changes":[]}\n' ;;
esac
`

type secretsFixture struct {
	s         *Server
	st        *store.FSStore
	runner    *dill.Runner
	calls     string
	providers *fakeProviders
}

func secretsServer(t *testing.T) secretsFixture {
	t.Helper()
	s, st, runner, calls := dispatcherServer(t)
	if err := os.WriteFile(strings.TrimSuffix(calls, ".calls"), []byte(secretDill), 0700); err != nil {
		t.Fatal(err)
	}
	p := &fakeProviders{}
	s.secrets.Providers = p
	return secretsFixture{s, st, runner, calls, p}
}

func (f secretsFixture) bind(t *testing.T) {
	t.Helper()
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.secrets.Store.Set("example", "db-password", snapshot.Revision, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}); err != nil {
		t.Fatal(err)
	}
}

func (f secretsFixture) log(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_ = os.Remove(f.calls)
	return string(b)
}

func (f secretsFixture) webhook(t *testing.T, action, id string) webhooks.TriggerResult {
	t.Helper()
	d := f.s.webhookDispatcher.(*webhookDispatcher)
	stack, err := f.st.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	return d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}, webhooks.IncomingRequest{ID: id})
}

var bearer = map[string]string{"Authorization": "Bearer fixture-token"}

func captureLog(t *testing.T) *bytes.Buffer {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

// assertOrder requires the write to precede the lifecycle command.
func assertOrder(t *testing.T, calls, verb string) {
	t.Helper()
	write := strings.Index(calls, "secrets write -p example --name db-password --uid 7 --gid 8 --mode 0440 --secrets-dir /run/dill/secrets")
	run := -1
	for offset, line := 0, ""; offset < len(calls); offset += len(line) + 1 {
		line, _, _ = strings.Cut(calls[offset:], "\n")
		if (strings.HasPrefix(line, "-f ") && strings.Contains(line, " "+verb)) || strings.HasPrefix(line, "operation "+verb+" ") {
			run = offset
			break
		}
	}
	if write < 0 || run < write {
		t.Fatalf("%s did not follow the secret write:\n%s", verb, calls)
	}
	if strings.Contains(calls, sentinel) {
		t.Fatal("value passed in argv")
	}
}

func TestSecretsAreWrittenBeforeEveryLocalOperation(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	f.bind(t)
	verbs := map[string]string{"plan": "plan", "deploy": "up", "start": "start", "restart": "restart"}
	for action, verb := range verbs {
		if result := f.webhook(t, action, "req_secret_"+action); result.Status != "completed" {
			t.Fatalf("webhook %s: %+v", action, result)
		}
		assertOrder(t, f.log(t), verb)
	}
	for action, verb := range verbs {
		code, body := operate(t, f.s, verb)
		if code != http.StatusOK || strings.Contains(body, sentinel) || strings.Contains(body, "brine:error") {
			t.Fatalf("api %s: %d %s", action, code, body)
		}
		assertOrder(t, f.log(t), verb)
	}
	cookie, _ := secretsLogin(t, f.s)
	w := request(f.s, http.MethodGet, "/web/stacks/example/plan", "", map[string]string{"Cookie": cookie})
	if w.Code != http.StatusOK {
		t.Fatalf("web plan: %d %s", w.Code, w.Body)
	}
	assertOrder(t, f.log(t), "plan")
	written, err := os.ReadFile(strings.TrimSuffix(f.calls, ".calls") + ".stdin")
	if err != nil || !strings.HasPrefix(string(written), sentinel) {
		t.Fatalf("value not sent on stdin: %v", err)
	}
	// Stop and down start nothing and write nothing.
	for _, verb := range []string{"stop", "down"} {
		operate(t, f.s, verb)
		if calls := f.log(t); strings.Contains(calls, "secrets") {
			t.Fatalf("%s prepared secrets:\n%s", verb, calls)
		}
	}
	if strings.Contains(logs.String()+auditFile(t, f.s), sentinel) {
		t.Fatal("value reached a log")
	}
}

// A file Brine does not manage is still named when Dill refuses a local start.
func TestRefusedLocalOperationNamesTheSecretFile(t *testing.T) {
	f := secretsServer(t)
	if err := os.WriteFile(strings.TrimSuffix(f.calls, ".calls")+".deny", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"start", "restart"} {
		_, body := operate(t, f.s, verb)
		if !strings.Contains(body, "[brine:error]") || strings.Contains(body, "[brine:unknown]") || !strings.Contains(body, "Secret files on this host: api-key (missing)") {
			t.Fatalf("%s: %s", verb, body)
		}
	}
}

func TestStacksWithoutBindingsNeverRunSecretCommands(t *testing.T) {
	f := secretsServer(t)
	for _, verb := range []string{"up", "start", "restart", "plan"} {
		operate(t, f.s, verb)
	}
	if result := f.webhook(t, "deploy", "req_unbound"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	if calls := f.log(t); strings.Contains(calls, "secrets") || !strings.Contains(calls, " up") {
		t.Fatalf("unexpected commands:\n%s", calls)
	}
}

func TestFailedSecretPreparationStartsNothing(t *testing.T) {
	for name, fail := range map[string]func(secretsFixture){
		"acquisition": func(f secretsFixture) { f.providers.err = secrets.ErrNotFound },
		"write": func(f secretsFixture) {
			_ = os.WriteFile(strings.TrimSuffix(f.calls, ".calls")+".refuse", nil, 0600)
		},
		"no providers": func(f secretsFixture) { f.s.secrets.Providers = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := secretsServer(t)
			logs := captureLog(t)
			f.bind(t)
			fail(f)
			for _, verb := range []string{"up", "start", "restart", "plan"} {
				code, body := operate(t, f.s, verb)
				if !strings.Contains(body, "Secrets unavailable: db-password (") || !strings.Contains(body, "No operation was started.") || strings.Contains(body, sentinel) {
					t.Fatalf("%s: %d %s", verb, code, body)
				}
			}
			for _, action := range []string{"deploy", "start", "restart", "plan"} {
				result := f.webhook(t, action, "req_failed_"+action)
				if result.Status != "rejected" || result.Reason != "secrets_unavailable" {
					t.Fatalf("webhook %s: %+v", action, result)
				}
			}
			for _, line := range strings.Split(f.log(t), "\n") {
				if strings.HasPrefix(line, "-f ") || strings.HasPrefix(line, "operation ") {
					t.Fatalf("operation started: %s", line)
				}
			}
			if strings.Contains(logs.String()+auditFile(t, f.s), sentinel) {
				t.Fatal("value reached a log")
			}
		})
	}
}

func TestDeletedBindingRemovesManagedFileBeforeNextOperation(t *testing.T) {
	f := secretsServer(t)
	f.bind(t)
	f.webhook(t, "deploy", "req_before")
	f.log(t)
	if err := f.s.secrets.Store.Set("example", "db-password", 1, "admin", nil); err != nil {
		t.Fatal(err)
	}
	if result := f.webhook(t, "deploy", "req_after"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	calls := f.log(t)
	if !strings.HasPrefix(calls, "secrets remove -p example --name db-password") || strings.Contains(calls, "requirements") {
		t.Fatalf("unexpected commands:\n%s", calls)
	}
	f.webhook(t, "deploy", "req_clean")
	if calls := f.log(t); strings.Contains(calls, "secrets") {
		t.Fatalf("removal repeated:\n%s", calls)
	}
}

func TestStartupRewriteWritesFilesOnly(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	f.bind(t)
	// Nothing was written yet, so there is nothing to restore.
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); calls != "" {
		t.Fatalf("unwritten binding rewritten:\n%s", calls)
	}
	f.webhook(t, "deploy", "req_startup")
	f.log(t)
	f.s.rewriteSecrets(context.Background())
	calls := f.log(t)
	if !strings.Contains(calls, "secrets write") || strings.Contains(calls, "\n-f ") {
		t.Fatalf("unexpected commands:\n%s", calls)
	}
	if !strings.Contains(logs.String(), "rewrote managed files for 1 stacks; 0 failed") || strings.Contains(logs.String(), "db-password") || strings.Contains(logs.String(), sentinel) {
		t.Fatalf("log: %s", logs)
	}
}

func TestStartupRewriteSkipsRemoteAndProtectedStacks(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	f.webhook(t, "deploy", "req_written")
	f.log(t)

	gate := f.runner.BeforeLegacyAction
	f.runner.BeforeLegacyAction = func(context.Context, string) error { return errors.New("protected deployment") }
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); calls != "" {
		t.Fatalf("protected stack written:\n%s", calls)
	}
	f.runner.BeforeLegacyAction = gate

	stack, err := f.st.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	remote := *stack
	remote.RemoteGit = &store.RemoteGitPolicy{Enabled: true}
	f.s.store = fixedStore{f.st, &remote}
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); calls != "" {
		t.Fatalf("remote stack written locally:\n%s", calls)
	}
}

type fixedStore struct {
	store.StackStore
	stack *store.Stack
}

func (s fixedStore) Get(string) (*store.Stack, error) { return s.stack, nil }

func TestUnidentifiedStackStartsNothing(t *testing.T) {
	f := secretsServer(t)
	for name, resolve := range map[string]func(string) (string, error){
		"error":   func(string) (string, error) { return "", errors.New("unknown") },
		"empty":   func(string) (string, error) { return "", nil },
		"missing": nil,
	} {
		f.runner.ResolveStack = resolve
		err := f.runner.PrepareSecrets(context.Background(), "/anywhere/compose.pkl")
		var safe *secretfiles.Error
		if !errors.As(err, &safe) {
			t.Fatalf("%s identity allowed an operation: %v", name, err)
		}
	}
}

func secretsLogin(t *testing.T, s *Server) (cookie, csrf string) {
	t.Helper()
	login := request(s, http.MethodPost, "/login", "user=admin&password=fixture-only-password", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	for _, c := range login.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c.Name + "=" + c.Value
		}
	}
	if cookie == "" {
		t.Fatal("login failed")
	}
	page := request(s, http.MethodGet, "/stacks/example", "", map[string]string{"Cookie": cookie})
	match := csrfInput.FindStringSubmatch(page.Body.String())
	if match == nil {
		t.Fatal("no CSRF token on the page")
	}
	return cookie, match[1]
}

var csrfInput = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

// operate runs an API lifecycle action over a real connection, which streamed
// output requires.
func operate(t *testing.T, s *Server, verb string) (int, string) {
	t.Helper()
	server := httptest.NewServer(s.router)
	defer server.Close()
	method := http.MethodPost
	if verb == "plan" {
		method = http.MethodGet
	}
	req, err := http.NewRequest(method, server.URL+"/api/stacks/example/"+verb, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", bearer["Authorization"])
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestManagedSecretRoutes(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	cookie, csrf := secretsLogin(t, f.s)
	const path = "/stacks/example/managed-secrets"
	form := func(values url.Values, headers map[string]string) (int, string) {
		if headers == nil {
			headers = map[string]string{"Cookie": cookie}
		}
		headers["Content-Type"] = "application/x-www-form-urlencoded"
		w := request(f.s, http.MethodPost, path, values.Encode(), headers)
		return w.Code, w.Body.String()
	}
	save := url.Values{"_csrf": {csrf}, "revision": {"0"}, "action": {"save"}, "name": {"db-password"}, "connection": {"vault"}, "vaultPath": {"app/db"}, "property": {"password"}}
	noCSRF := url.Values{}
	for k, v := range save {
		if k != "_csrf" {
			noCSRF[k] = v
		}
	}
	if code, _ := form(noCSRF, nil); code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", code)
	}
	if code, _ := form(save, map[string]string{}); code == http.StatusSeeOther {
		t.Fatalf("no session: %d", code)
	}
	if code, _ := form(save, map[string]string{"Authorization": "Bearer fixture-token"}); code != http.StatusForbidden {
		t.Fatalf("bearer: %d", code)
	}
	withValue := url.Values{"value": {sentinel}}
	for k, v := range save {
		withValue[k] = v
	}
	if code, body := form(withValue, nil); code != http.StatusBadRequest || strings.Contains(body, sentinel) {
		t.Fatalf("value field: %d %s", code, body)
	}
	if code, body := form(save, nil); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, body)
	}
	if code, _ := form(save, nil); code != http.StatusConflict {
		t.Fatalf("stale revision: %d", code)
	}
	page := request(f.s, http.MethodGet, "/stacks/example", "", map[string]string{"Cookie": cookie})
	panel := request(f.s, http.MethodGet, "/web/stacks/example/managed-secrets", "", map[string]string{"Cookie": cookie})
	if !strings.Contains(page.Body.String(), `hx-get="/web/stacks/example/managed-secrets"`) || strings.Contains(page.Body.String(), "Reference-only bindings") {
		t.Fatal("stack page does not load the managed secrets panel")
	}
	for _, want := range []string{"db-password", "Managed by Brine · vault", "Vault · app/db / password · current version", "<code>present</code>"} {
		if !strings.Contains(panel.Body.String(), want) {
			t.Fatalf("panel missing %q:\n%s", want, panel.Body)
		}
	}
	f.webhook(t, "deploy", "req_panel")
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil || snapshot.Bindings["db-password"].Actor != "admin" || snapshot.Bindings["db-password"].UpdatedAt.IsZero() {
		t.Fatalf("actor and time not recorded: %+v %v", snapshot, err)
	}
	raw, err := os.ReadFile(filepath.Join(f.s.cfg.DataDir, "managed-secrets", "bindings.json"))
	if err != nil {
		t.Fatal(err)
	}
	history := request(f.s, http.MethodGet, "/web/stacks/example/local-attempts", "", map[string]string{"Cookie": cookie})
	api := request(f.s, http.MethodGet, "/api/stacks/example", "", bearer)
	seen := page.Body.String() + panel.Body.String() + history.Body.String() + api.Body.String() + string(raw) + auditFile(t, f.s) + logs.String()
	if strings.Contains(seen, sentinel) {
		t.Fatal("value exposed")
	}
	if !strings.Contains(auditFile(t, f.s), "stack.managed-secrets.bind") {
		t.Fatal("binding change not audited")
	}

	// A broker-registered stack keeps the broker panel and refuses bindings.
	f.s.secrets.Protected = func(string) (bool, error) { return true, nil }
	remove := url.Values{"_csrf": {csrf}, "revision": {"1"}, "action": {"delete"}, "name": {"db-password"}}
	for _, values := range []url.Values{save, remove} {
		if code, _ := form(values, nil); code != http.StatusForbidden {
			t.Fatalf("registered stack accepted a binding change: %d", code)
		}
	}
	page = request(f.s, http.MethodGet, "/stacks/example", "", map[string]string{"Cookie": cookie})
	if strings.Contains(page.Body.String(), "managed-secrets") || !strings.Contains(page.Body.String(), "Reference-only bindings") {
		t.Fatal("broker stack shows the managed panel")
	}
	f.log(t)
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); calls != "" {
		t.Fatalf("broker stack had files written:\n%s", calls)
	}
}

func TestRecreatedStackDoesNotInheritBindings(t *testing.T) {
	f := secretsServer(t)
	f.bind(t)
	if err := f.st.Delete("example"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Create("example", "config { engine = \"docker\" }\n"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil || len(snapshot.Bindings) != 0 {
		t.Fatalf("inherited: %+v %v", snapshot, err)
	}
}
