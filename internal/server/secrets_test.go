package server

import (
	"bytes"
	"context"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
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
func (p *fakeProviders) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "vault", Kind: "Vault KV v2"}}
}
func (p *fakeProviders) View() secretproviders.View { return p }

// secretHost is the synthetic Brine's own agent with secret files. It records
// each call in order, and the values it was sent apart from them.
type secretHost struct {
	*syntheticHost
	mu           sync.Mutex
	calls        []string
	values       []string
	stacks       []string
	refuseWrite  bool
	refuseRemove bool
	// refusal and writeErr are how a write is answered, if not in success, and
	// fileStatus and external what the host says of a file.
	refusal    string
	writeErr   error
	fileStatus string
	external   bool
	// grants is what the recipe declares; db-password unless set.
	grants []*agentapi.SecretGrant
}

func (h *secretHost) record(call string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
}

// take returns the calls so far and forgets them.
func (h *secretHost) take() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := strings.Join(h.calls, "\n")
	h.calls = nil
	return out
}

func actionName(a agentapi.DeployAction) string {
	return strings.ToLower(strings.TrimPrefix(a.String(), "DEPLOY_ACTION_"))
}

func (h *secretHost) Describe(ctx context.Context, in *agentapi.DescribeRequest, opts ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	desc, err := h.syntheticHost.Describe(ctx, in, opts...)
	if err == nil {
		desc.Deploy.SecretFiles = true
	}
	return desc, err
}
func (h *secretHost) Plan(ctx context.Context, in *agentapi.PlanRequest, opts ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	h.record("plan " + actionName(in.GetRequest().GetAction()))
	return h.syntheticHost.Plan(ctx, in, opts...)
}
func (h *secretHost) Apply(ctx context.Context, in *agentapi.ApplyRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	h.record("apply " + actionName(in.GetRequest().GetAction()))
	return h.syntheticHost.Apply(ctx, in, opts...)
}
func (h *secretHost) SecretRequirements(context.Context, *agentapi.SecretRequirementsRequest, ...grpc.CallOption) (*agentapi.SecretRequirementsResponse, error) {
	h.record("secrets requirements")
	grants := h.grants
	if grants == nil {
		grants = []*agentapi.SecretGrant{{Name: "db-password", Uid: 7, Gid: 8, Mode: 0o440}}
	}
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: &agentapi.SecretGrants{Items: grants}}}, nil
}
func (h *secretHost) SecretStatus(_ context.Context, in *agentapi.SecretStatusRequest, _ ...grpc.CallOption) (*agentapi.SecretStatusResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	status := h.fileStatus
	if status == "" {
		status = "present"
	}
	states := []*agentapi.SecretState{}
	for _, g := range in.GetGrants() {
		states = append(states, &agentapi.SecretState{Grant: g, Managed: !h.external, Status: status})
	}
	return &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: &agentapi.SecretStates{Items: states}}}, nil
}
func (h *secretHost) WriteSecret(_ context.Context, in *agentapi.WriteSecretRequest, _ ...grpc.CallOption) (*agentapi.WriteSecretResponse, error) {
	g := in.GetGrant()
	h.record("secrets write " + g.GetName())
	h.mu.Lock()
	h.values = append(h.values, string(in.GetValue()))
	h.stacks = append(h.stacks, in.GetStack())
	refuse, refusal, writeErr := h.refuseWrite, h.refusal, h.writeErr
	h.mu.Unlock()
	if writeErr != nil {
		return nil, writeErr
	}
	if refusal != "" {
		return &agentapi.WriteSecretResponse{Refusal: &agentapi.Refusal{Reason: refusal}}, nil
	}
	if refuse {
		return &agentapi.WriteSecretResponse{Refusal: &agentapi.Refusal{Reason: "secret_file_external"}}, nil
	}
	if g.GetUid() != 7 || g.GetGid() != 8 || g.GetMode() != 0o440 {
		return &agentapi.WriteSecretResponse{Refusal: &agentapi.Refusal{Reason: "invalid_request"}}, nil
	}
	return &agentapi.WriteSecretResponse{}, nil
}

// No stack was moved off this host.
func (h *secretHost) MoveStatus(context.Context, *agentapi.MoveStatusRequest, ...grpc.CallOption) (*agentapi.MoveStatusResponse, error) {
	return &agentapi.MoveStatusResponse{Answer: &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}}, nil
}

func (h *secretHost) RemoveSecret(_ context.Context, in *agentapi.RemoveSecretRequest, _ ...grpc.CallOption) (*agentapi.RemoveSecretResponse, error) {
	h.record("secrets remove " + in.GetName())
	if h.refuseRemove {
		return &agentapi.RemoveSecretResponse{Refusal: &agentapi.Refusal{Reason: "secret_file_unavailable"}}, nil
	}
	return &agentapi.RemoveSecretResponse{Removed: true}, nil
}

type secretsFixture struct {
	s         *Server
	st        *store.FSStore
	runner    *dill.Runner
	host      *secretHost
	providers *fakeProviders
}

func secretsServer(t *testing.T) secretsFixture {
	t.Helper()
	s, st, runner, synthetic := dispatcherServer(t)
	host := &secretHost{syntheticHost: synthetic}
	s.Hosts.Local = host
	p := &fakeProviders{}
	s.secrets.SetProviders(p)
	return secretsFixture{s, st, runner, host, p}
}

func (f secretsFixture) bind(t *testing.T) {
	t.Helper()
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, f.s.secrets.Store.Set("example", "db-password", snapshot.Revision, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}))
}

func (f secretsFixture) log(t *testing.T) string { t.Helper(); return f.host.take() }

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

// assertOrder requires the last write of the file to precede the call that
// uses it, the plan or the apply of verb.
func assertOrder(t *testing.T, calls, use string) {
	t.Helper()
	run := strings.Index(calls, use)
	write := strings.LastIndex(calls[:max(run, 0)], "secrets write db-password")
	if run < 0 || write < 0 {
		t.Fatalf("%s did not follow the secret write:\n%s", use, calls)
	}
}

func TestSecretsAreWrittenBeforeEveryLocalOperation(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	f.bind(t)
	uses := map[string]string{"plan": "plan up", "deploy": "apply up", "start": "apply start", "restart": "apply restart"}
	for action, use := range uses {
		if result := f.webhook(t, action, "req_secret_"+action); result.Status != "completed" {
			t.Fatalf("webhook %s: %+v", action, result)
		}
		assertOrder(t, f.log(t), use)
	}
	for verb, use := range map[string]string{"plan": "plan up", "up": "apply up", "start": "apply start", "restart": "apply restart"} {
		code, body := operate(t, f.s, verb)
		if code != http.StatusOK || strings.Contains(body, sentinel) || strings.Contains(body, "brine:error") {
			t.Fatalf("api %s: %d %s", verb, code, body)
		}
		assertOrder(t, f.log(t), use)
	}
	for _, v := range f.host.values {
		if v != sentinel {
			t.Fatalf("written value %q", v)
		}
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

func TestStacksWithoutBindingsNeverWriteSecretFiles(t *testing.T) {
	t.Parallel()
	f := secretsServer(t)
	for _, verb := range []string{"up", "start", "restart", "plan"} {
		operate(t, f.s, verb)
	}
	if result := f.webhook(t, "deploy", "req_unbound"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	if calls := f.log(t); strings.Contains(calls, "secrets write") || strings.Contains(calls, "secrets remove") || !strings.Contains(calls, "apply up") {
		t.Fatalf("unexpected calls:\n%s", calls)
	}
}

func TestFailedSecretPreparationStartsNothing(t *testing.T) {
	for name, fail := range map[string]func(secretsFixture){
		"acquisition":  func(f secretsFixture) { f.providers.err = secrets.ErrNotFound },
		"write":        func(f secretsFixture) { f.host.refuseWrite = true },
		"no providers": func(f secretsFixture) { f.s.secrets.SetProviders(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			f := secretsServer(t)
			logs := captureLog(t)
			f.bind(t)
			fail(f)
			for _, verb := range []string{"up", "start", "restart", "plan"} {
				code, body := operate(t, f.s, verb)
				if code == http.StatusOK || !strings.Contains(body, "secrets_unavailable") || strings.Contains(body, sentinel) {
					t.Fatalf("%s: %d %s", verb, code, body)
				}
			}
			for _, action := range []string{"deploy", "start", "restart", "plan"} {
				result := f.webhook(t, action, "req_failed_"+action)
				if result.Status != "rejected" || result.Reason != "secrets_unavailable" {
					t.Fatalf("webhook %s: %+v", action, result)
				}
			}
			for call := range strings.SplitSeq(f.log(t), "\n") {
				if strings.HasPrefix(call, "plan ") || strings.HasPrefix(call, "apply ") {
					t.Fatalf("operation started: %s", call)
				}
			}
			if strings.Contains(logs.String()+auditFile(t, f.s), sentinel) {
				t.Fatal("value reached a log")
			}
		})
	}
}

func TestDeletedBindingRemovesManagedFileBeforeNextOperation(t *testing.T) {
	t.Parallel()
	f := secretsServer(t)
	f.bind(t)
	f.webhook(t, "deploy", "req_before")
	f.log(t)
	testutil.OK(t, f.s.secrets.Store.Set("example", "db-password", 1, "admin", nil))
	if result := f.webhook(t, "deploy", "req_after"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	calls := f.log(t)
	remove, plan := strings.Index(calls, "secrets remove db-password"), strings.Index(calls, "plan up")
	if remove < 0 || plan < remove || strings.Contains(calls, "secrets write") {
		t.Fatalf("unexpected calls:\n%s", calls)
	}
	f.webhook(t, "deploy", "req_clean")
	if calls := f.log(t); strings.Contains(calls, "secrets remove") {
		t.Fatalf("removal repeated:\n%s", calls)
	}
}

func TestStartupRewriteWritesFilesOnly(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	f.bind(t)
	// Nothing was written yet, so there is nothing to restore.
	f.s.rewriteSecrets(context.Background())
	if calls := f.log(t); strings.Contains(calls, "secrets write") {
		t.Fatalf("unwritten binding rewritten:\n%s", calls)
	}
	f.webhook(t, "deploy", "req_startup")
	f.log(t)
	f.s.rewriteSecrets(context.Background())
	calls := f.log(t)
	if !strings.Contains(calls, "secrets write") || strings.Contains(calls, "plan ") || strings.Contains(calls, "apply ") {
		t.Fatalf("unexpected calls:\n%s", calls)
	}
	if !strings.Contains(logs.String(), "rewrote managed files for 1 stacks; 0 failed") || strings.Contains(logs.String(), "db-password") || strings.Contains(logs.String(), sentinel) {
		t.Fatalf("log: %s", logs)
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
	page := request(s, http.MethodGet, "/stacks/local/example", "", map[string]string{"Cookie": cookie})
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
	return operateOn(t, s, "example", verb)
}

// operateOn is operate for the named stack.
func operateOn(t *testing.T, s *Server, stack, verb string) (int, string) {
	t.Helper()
	server := httptest.NewServer(s.router)
	defer server.Close()
	method := http.MethodPost
	if verb == "plan" {
		method = http.MethodGet
	}
	req, err := http.NewRequest(method, server.URL+"/api/stacks/local/"+stack+"/"+verb, nil)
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
	const path = "/stacks/local/example/managed-secrets"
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
	maps.Copy(withValue, save)
	if code, body := form(withValue, nil); code != http.StatusBadRequest || strings.Contains(body, sentinel) {
		t.Fatalf("value field: %d %s", code, body)
	}
	if code, body := form(save, nil); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, body)
	}
	if code, _ := form(save, nil); code != http.StatusConflict {
		t.Fatalf("stale revision: %d", code)
	}
	page := request(f.s, http.MethodGet, "/stacks/local/example", "", map[string]string{"Cookie": cookie})
	panel := request(f.s, http.MethodGet, "/web/stacks/local/example/managed-secrets", "", map[string]string{"Cookie": cookie})
	if !strings.Contains(page.Body.String(), `hx-get="/web/stacks/local/example/managed-secrets"`) || strings.Contains(page.Body.String(), "Reference-only bindings") {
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
	raw, err := os.ReadFile(filepath.Join(f.s.Config.DataDir, "managed-secrets", "bindings.json"))
	if err != nil {
		t.Fatal(err)
	}
	api := request(f.s, http.MethodGet, "/api/stacks/local/example", "", bearer)
	seen := page.Body.String() + panel.Body.String() + api.Body.String() + string(raw) + auditFile(t, f.s) + logs.String()
	if strings.Contains(seen, sentinel) {
		t.Fatal("value exposed")
	}
	if !strings.Contains(auditFile(t, f.s), "stack.managed-secrets.bind") {
		t.Fatal("binding change not audited")
	}
}

// A stack's name may have '_' or start with a digit, which Dill takes no secret
// files for. The panel says so instead of offering a binding.
func TestStackNameThatCannotUseSecrets(t *testing.T) {
	t.Parallel()
	f := secretsServer(t)
	cookie, csrf := secretsLogin(t, f.s)
	for _, name := range []string{"my_app", "2048"} {
		if _, err := f.st.Create(name, "\n"); err != nil {
			t.Fatal(err)
		}
		panel := request(f.s, http.MethodGet, "/web/stacks/local/"+name+"/managed-secrets", "", map[string]string{"Cookie": cookie})
		if body := panel.Body.String(); !strings.Contains(body, "cannot use secrets") || strings.Contains(body, "Save binding") {
			t.Fatalf("%s panel: %s", name, body)
		}
		save := url.Values{"_csrf": {csrf}, "revision": {"0"}, "action": {"save"}, "name": {"db-password"}, "connection": {"vault"}, "vaultPath": {"app/db"}, "property": {"password"}}
		w := request(f.s, http.MethodPost, "/stacks/local/"+name+"/managed-secrets", save.Encode(), map[string]string{"Cookie": cookie, "Content-Type": "application/x-www-form-urlencoded"})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cannot use secrets") {
			t.Fatalf("%s save: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestRecreatedStackDoesNotInheritBindings(t *testing.T) {
	t.Parallel()
	f := secretsServer(t)
	f.bind(t)
	testutil.OK(t, f.st.Delete("example"))
	if _, err := f.st.Create("example", "engine = \"docker\"\n"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.s.secrets.Store.Load("example")
	if err != nil || len(snapshot.Bindings) != 0 {
		t.Fatalf("inherited: %+v %v", snapshot, err)
	}
}
