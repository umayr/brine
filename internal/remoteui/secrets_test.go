package remoteui

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/auth"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
)

const remoteSentinel = "SENTINEL-remote-value-91c2"

type remoteProviders struct{}

func (remoteProviders) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.NewValue([]byte(remoteSentinel))
}
func (remoteProviders) ManagedConnections() []secretproviders.Connection { return nil }

// secretAgent is a pinned HTTPS agent that records routes in arrival order.
type secretAgent struct {
	mu        sync.Mutex
	routes    []string
	writes    []map[string]any
	supported bool
	refuse    bool
	none      bool
	// Failure injection: the preview or apply fails, and what status reports.
	failPreview, failApply bool
	failRequirements       bool
	refusedCode            string // the apply is refused with this code
	files                  string // secrets status entries; empty means the route is missing
}

func (a *secretAgent) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.routes
	a.routes = nil
	return out
}

func mustIntents(t *testing.T, fs *store.FSStore) []store.ManualDeploymentIntent {
	t.Helper()
	rows, err := fs.ListManualIntents()
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(rows, func(i store.ManualDeploymentIntent) bool { return i.Resolved })
}

func TestRemoteOperationsWriteSecretsFirst(t *testing.T) {
	ctx := context.Background()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	monitor := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	deploy := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	const socket = "unix:///run/docker.sock"
	const engine = "11111111-1111-4111-8111-111111111111"
	journal, stageID := strings.Repeat("a", 32), strings.Repeat("1", 32)
	raw, err := os.ReadFile("../dill/testdata/dill-0.26.0/preflight/preview-up-create.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct{ Stdout json.RawMessage }
	if json.Unmarshal(raw, &golden) != nil {
		t.Fatal("fixture")
	}
	plan := []byte(strings.ReplaceAll(string(golden.Stdout), "sha256:"+strings.Repeat("1", 64), fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))))
	// The read-only ownership probe automation performs before a source action.
	raw, err = os.ReadFile("../dill/testdata/dill-0.26.0/preflight/preview-up-config-noop.json")
	if err != nil {
		t.Fatal(err)
	}
	var owner struct{ Stdout map[string]any }
	if json.Unmarshal(raw, &owner) != nil {
		t.Fatal("owner fixture")
	}
	owner.Stdout["operation"], owner.Stdout["stack"] = "stop", "synthetic"
	owner.Stdout["target"].(map[string]any)["endpointDigest"] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))
	for _, v := range owner.Stdout["resources"].([]any) {
		row := v.(map[string]any)
		row["action"] = "retain"
		if row["kind"] == "container" {
			row["action"] = "stop"
		}
	}
	agentState := &secretAgent{supported: true}
	var catalog string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := deploy
		if r.URL.Path == "/v1/session" || r.URL.Path == "/v1/capabilities" {
			expected = monitor
		}
		if r.Header.Get("Authorization") != "Bearer "+expected {
			t.Error("credential crossing on " + r.URL.Path)
			w.WriteHeader(403)
			return
		}
		if r.URL.Path != "/v1/session" && r.URL.Path != "/v1/capabilities" {
			agentState.mu.Lock()
			agentState.routes = append(agentState.routes, r.URL.Path)
			agentState.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/session":
			var q struct{ Nonce string }
			json.NewDecoder(r.Body).Decode(&q)
			p := agentclient.Proof{AgentID: fmt.Sprintf("%x", sha256.Sum256(pub)), AgentPublicKey: base64.RawURLEncoding.EncodeToString(pub), EngineID: engine, Generation: 1, EngineKind: "docker", EngineSocket: socket, DaemonID: "daemon", Epoch: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Nonce: q.Nonce}
			msg, _ := agentclient.SessionBytes(p)
			p.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, msg))
			b, _ := json.Marshal(p)
			fmt.Fprintf(w, `{"version":"brine.agent.read/1","requestId":%q,"data":%s}`, r.Header.Get("X-Request-Id"), b)
		case "/v1/capabilities":
			extra := ""
			agentState.mu.Lock()
			if agentState.supported {
				extra = `,"secrets"`
			}
			agentState.mu.Unlock()
			fmt.Fprintf(w, `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"],"deployment_grants":["journal","stop-preview","stage","manifest","preview","restart-preview","restart"%s]}`, extra)
		case "/v1/secrets/write":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("write body")
			}
			agentState.mu.Lock()
			agentState.writes = append(agentState.writes, body)
			refuse := agentState.refuse
			agentState.mu.Unlock()
			if refuse {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"error":"external"}`)
				return
			}
			fmt.Fprint(w, `{"status":"written"}`)
		case "/v1/secrets/requirements":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if len(body) != 3 || body["stack"] != "synthetic" || body["stageId"] != stageID || len(body["manifestSha256"]) != 64 {
				t.Error("requirements body", body)
			}
			if agentState.failRequirements {
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"error":"unavailable"}`)
				return
			}
			agentState.mu.Lock()
			none := agentState.none
			agentState.mu.Unlock()
			// The charset parameter is legitimate and must be accepted.
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			if none {
				fmt.Fprint(w, `{"contract":"dill.secrets/1","secrets":[]}`)
				return
			}
			fmt.Fprint(w, `{"contract":"dill.secrets/1","secrets":[{"name":"db-password","uid":7,"gid":8,"mode":"0440"}]}`)
		case "/v1/secrets/status":
			var body map[string]json.RawMessage
			json.NewDecoder(r.Body).Decode(&body)
			// Grants only: no stage, so nothing is evaluated.
			if len(body) != 2 || string(body["stack"]) != `"synthetic"` || string(body["secrets"]) != `[{"name":"db-password","uid":7,"gid":8,"mode":"0440"}]` {
				t.Error("status body", string(body["stack"]), string(body["secrets"]))
			}
			if agentState.files == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"contract":"dill.secrets/1","secrets":[%s]}`, agentState.files)
		case "/v1/snapshots":
			var q struct {
				Entrypoint string
				Files      []struct {
					Path  string
					Bytes []byte
				}
			}
			json.NewDecoder(r.Body).Decode(&q)
			type file struct {
				Path   string `json:"path"`
				Length int    `json:"length"`
				SHA256 string `json:"sha256"`
			}
			files := []file{}
			for _, f := range q.Files {
				files = append(files, file{f.Path, len(f.Bytes), fmt.Sprintf("%x", sha256.Sum256(f.Bytes))})
			}
			manifest, _ := json.Marshal(struct {
				Schema     string `json:"schema"`
				Entrypoint string `json:"entrypoint"`
				Files      []file `json:"files"`
			}{"dill.snapshot.manifest.v1", q.Entrypoint, files})
			catalog = fmt.Sprintf(`{"stage_id":%q,"manifest":%s,"manifest_sha256":"%x"}`, stageID, manifest, sha256.Sum256(manifest))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"status":"staged","stage_id":%q}`, stageID)
		case "/v1/snapshots/" + stageID:
			fmt.Fprint(w, catalog)
		case "/v1/deploy/journal":
			w.Header().Set("X-Dill-Journal-Id", journal)
			fmt.Fprintf(w, `{"journalId":%q}`, journal)
		case "/v1/deploy/stop-preview":
			w.Header().Set("X-Dill-Journal-Id", journal)
			w.Header().Set("X-Dill-Deployment-Mode", "stop")
			w.Header().Set("X-Dill-Prior-Request", strings.Repeat("b", 32))
			json.NewEncoder(w).Encode(owner.Stdout)
		case "/v1/deploy/preview":
			if agentState.failPreview {
				// A closed connection ends the client's session.
				w.Header().Set("Connection", "close")
				http.Error(w, "deployment preview unavailable", http.StatusConflict)
				return
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			w.Header().Set("X-Dill-Create-Enabled", "1")
			w.Write(plan)
		case "/v1/deploy/journal-apply":
			var f map[string]string
			json.NewDecoder(r.Body).Decode(&f)
			w.Header().Set("X-Dill-Journal-Id", journal)
			if agentState.refusedCode != "" {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprintf(w, `{"refused":{"code":%q,"message":"refused","effects":"none"}}`, agentState.refusedCode)
				return
			}
			if agentState.failApply {
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"failed","effects":"none","operationId":%q}`, f["requestId"], "op_"+f["requestId"])
				return
			}
			fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"succeeded","effects":"complete","operationId":%q}`, f["requestId"], "op_"+f["requestId"])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	pin := sha256.Sum256(server.Certificate().Raw)
	bundle := fmt.Sprintf(`{"version":1,"certificateSha256":%q,"token":%q,"agentPublicKey":%q,"engineId":%q,"generation":1,"engineKind":"docker","engineSocket":%q,"daemonId":"daemon"}`, hex.EncodeToString(pin[:]), monitor, hex.EncodeToString(pub), engine, socket)
	reg, err := targetregistry.Open(filepath.Join(t.TempDir(), "targets"))
	if err != nil {
		t.Fatal(err)
	}
	record := targetregistry.Record{ID: "demo", Revision: 1, HTTPSAddress: strings.TrimPrefix(server.URL, "https://"), HTTPSPairing: targetregistry.PairingSecret(bundle)}
	if err = reg.AddContext(ctx, record, record); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	repository := filepath.Join(data, "stacks", "synthetic", "repo")
	os.MkdirAll(repository, 0700)
	os.WriteFile(filepath.Join(repository, "compose.pkl"), []byte("value = 42\n"), 0600)
	for _, args := range [][]string{{"init", "--initial-branch=main"}, {"add", "compose.pkl"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "synthetic"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repository
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git %v: %s", err, out)
		}
	}
	fs, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fs.CreateFromGit("synthetic", &store.GitSource{URL: repository, Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	manager := secretfiles.NewManager(secretfiles.NewStore(data, fs))
	manager.Providers = remoteProviders{}
	a, _ := auth.New(auth.Config{User: "admin", Password: "secret"})
	h, err := NewDeployment(a, reg, fs)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetDeploymentCredentials(testDeploymentCredentials(deploy))
	h.EnableSecrets(manager)
	h.EnableGit(gitpkg.New())

	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=secret"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loggedIn := httptest.NewRecorder()
	a.HandleLogin(loggedIn, login)
	cookie := loggedIn.Result().Cookies()[0]
	var csrf string
	send := func(method, path string, form url.Values) string {
		t.Helper()
		var body io.Reader
		if form != nil {
			form.Set("_csrf", csrf)
			body = strings.NewReader(form.Encode())
		}
		r := httptest.NewRequest(method, path, body)
		r.AddCookie(cookie)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		h.Protected().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), remoteSentinel) {
			t.Fatal("value rendered")
		}
		return w.Body.String()
	}
	field := func(page, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no %s in %s", name, page)
		}
		return m[1]
	}
	csrf = field(send("GET", "/remote/deployment", nil), "_csrf")
	stage := func() string {
		page := send("POST", "/remote/deployment/review", url.Values{"host": {"demo"}, "stack": {"synthetic"}})
		return send("POST", "/remote/deployment/stage", url.Values{"host": {"demo"}, "stack": {"synthetic"}, "id": {field(page, "id")}, "confirm": {"transfer"}})
	}

	// Without bindings the target sees no secret routes.
	stage()
	if routes := agentState.take(); slices.Contains(routes, "/v1/secrets/write") {
		t.Fatal("unbound stack wrote secrets", routes)
	}

	// A failed preview or apply names the files the target cannot use, also
	// for secrets Brine does not manage.
	const bad = `{"name":"db-password","uid":0,"gid":0,"mode":"0400","managed":false,"status":"missing"},{"name":"api-key","uid":0,"gid":0,"mode":"0400","managed":false,"status":"owner_mismatch"}`
	const named = "Secret files on the target: db-password (missing), api-key (owner_mismatch)"
	agentState.failPreview = true
	for files, want := range map[string]bool{bad: true, `{"name":"db-password","status":"present"}`: false, "": false} {
		agentState.files = files
		page := stage()
		if strings.Contains(page, named) != want || strings.Contains(page, "Secret files on the target") != want || !strings.Contains(page, "Staging or preview could not be confirmed") {
			t.Fatalf("preview failure with %q: %s", files, page)
		}
		if routes := agentState.take(); !slices.Contains(routes, "/v1/secrets/status") || slices.Contains(routes, "/v1/secrets/write") {
			t.Fatal("status not asked", routes)
		}
	}
	agentState.failPreview, agentState.failApply, agentState.files = false, true, bad
	review := stage()
	if failed := send("POST", "/remote/deployment/create", url.Values{"id": {field(review, "id")}, "confirm": {"create"}}); !strings.Contains(failed, named) {
		t.Fatal("apply failure not explained", failed)
	}
	// A coded refusal started nothing and is not a secrets failure.
	agentState.failApply, agentState.refusedCode = false, agentclient.RefusalStaleReview
	for _, intent := range mustIntents(t, fs) {
		if err = fs.ResolveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	review = stage()
	agentState.take()
	if refused := send("POST", "/remote/deployment/create", url.Values{"id": {field(review, "id")}, "confirm": {"create"}}); !strings.Contains(refused, "Nothing was started") || strings.Contains(refused, "Secret files on the target") {
		t.Fatal("refusal explained as a secrets failure", refused)
	}
	if routes := agentState.take(); slices.Contains(routes, "/v1/secrets/status") {
		t.Fatal("status asked after a refusal", routes)
	}
	for _, code := range []string{"BUSY", "STALE_REVIEW"} {
		if !refusedWithoutEffects(agentclient.DeploymentStatus{Effects: "none", Errors: []agentclient.StatusError{{Code: code}}}) {
			t.Fatal(code)
		}
	}
	if refusedWithoutEffects(agentclient.DeploymentStatus{Effects: "none"}) || refusedWithoutEffects(agentclient.DeploymentStatus{Effects: "none", Errors: []agentclient.StatusError{{Code: "SECRET_UNAVAILABLE"}}}) {
		t.Fatal("secret failure treated as a refusal")
	}
	agentState.refusedCode, agentState.files = "", ""
	for _, intent := range mustIntents(t, fs) {
		if err = fs.ResolveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	agentState.take()

	// Deploys of a stack without bindings record the grants too, when the target
	// can say; when it cannot, the deploy goes ahead all the same.
	redeploy := func() []string {
		t.Helper()
		review := stage()
		if created := send("POST", "/remote/deployment/create", url.Values{"id": {field(review, "id")}, "confirm": {"create"}}); !strings.Contains(created, "succeeded") {
			t.Fatal(created)
		}
		for _, intent := range mustIntents(t, fs) {
			if err := fs.ResolveManualIntent(intent); err != nil {
				t.Fatal(err)
			}
		}
		routes := agentState.take()
		if slices.Contains(routes, "/v1/secrets/write") {
			t.Fatal("unbound stack wrote secrets", routes)
		}
		return routes
	}
	recorded := func() error {
		_, err := manager.Store.Applied("synthetic", secretfiles.RemoteTarget("demo"))
		return err
	}
	agentState.failRequirements = true
	if routes := redeploy(); !slices.Contains(routes, "/v1/secrets/requirements") || recorded() == nil {
		t.Fatal("failed requirements were recorded", routes)
	}
	agentState.failRequirements, agentState.supported = false, false
	if routes := redeploy(); slices.Contains(routes, "/v1/secrets/requirements") || recorded() == nil {
		t.Fatal("target without the grant was asked", routes)
	}
	agentState.supported = true
	redeploy()
	if required, err := manager.Store.Applied("synthetic", secretfiles.RemoteTarget("demo")); err != nil || len(required) != 1 || required[0].UID != 7 {
		t.Fatal("unbound deploy not recorded", required, err)
	}

	if err = manager.Store.Set("synthetic", "db-password", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}); err != nil {
		t.Fatal(err)
	}
	// Remote source is never evaluated here: the target is asked about its
	// verified stage, and nothing is previewed until the files are written.
	before := func(routes []string, operation string) {
		t.Helper()
		write, run := slices.Index(routes, "/v1/secrets/write"), slices.Index(routes, operation)
		if write < 0 || run < write {
			t.Fatalf("secrets not written before %s: %v", operation, routes)
		}
	}

	// A target without the capability is refused: only its source is staged.
	agentState.supported = false
	if page := stage(); !strings.Contains(page, "target does not support managed secrets") {
		t.Fatal(page)
	}
	if routes := agentState.take(); slices.ContainsFunc(routes, func(route string) bool {
		return strings.HasPrefix(route, "/v1/secrets/") || route == "/v1/deploy/preview"
	}) {
		t.Fatal("unsupported target received a secret or preview request", routes)
	}
	agentState.supported, agentState.refuse = true, true
	if page := stage(); !strings.Contains(page, "db-password (write failed: an external file already exists at this path)") {
		t.Fatal(page)
	}
	if routes := agentState.take(); slices.Contains(routes, "/v1/deploy/preview") {
		t.Fatal("failed write still previewed", routes)
	}
	agentState.refuse = false
	agentState.writes = nil

	page := stage()
	routes := agentState.take()
	order := []string{"/v1/snapshots", "/v1/snapshots/" + stageID, "/v1/secrets/requirements", "/v1/secrets/write", "/v1/deploy/preview"}
	if !slices.Equal(routes, order) {
		t.Fatal("remote order", routes)
	}
	body := agentState.writes[0]
	if len(body) != 6 || body["stack"] != "synthetic" || body["name"] != "db-password" || body["uid"] != float64(7) || body["gid"] != float64(8) || body["mode"] != "0440" || body["value"] != base64.StdEncoding.EncodeToString([]byte(remoteSentinel)) {
		t.Fatalf("write body: %v", body)
	}
	created := send("POST", "/remote/deployment/create", url.Values{"id": {field(page, "id")}, "confirm": {"create"}})
	before(agentState.take(), "/v1/deploy/journal-apply")
	if !strings.Contains(created, "succeeded") {
		t.Fatal(created)
	}
	required, err := manager.Store.Applied("synthetic", secretfiles.RemoteTarget("demo"))
	if err != nil || len(required) != 1 || required[0].UID != 7 {
		t.Fatal("deploy not recorded", required, err)
	}

	// Settle the manual request so automation may own the stack.
	rows, err := fs.ListManualIntents()
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range rows {
		if !intent.Resolved {
			if err = fs.ResolveManualIntent(intent); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Start and restart reuse the recorded owners and modes.
	stack, _ := fs.Get("synthetic")
	policy := &store.RemoteGitPolicy{Enabled: true, Host: "demo", Target: targetDigest(record), Source: stack.RemoteGitSource(), Phase: "succeeded", Commit: strings.Repeat("c", 40), Seen: strings.Repeat("c", 40), DeploymentRequest: strings.Repeat("b", 32), DeploymentJournal: journal}
	if err = fs.SwapRemoteGit("synthetic", policy.Source, nil, policy); err != nil {
		t.Fatal(err)
	}
	targets, err := h.LifecycleTargets(ctx, "synthetic")
	if err != nil || len(targets) != 1 {
		t.Fatal(targets, err)
	}
	restart := func() (LifecycleResult, error) {
		return h.RunLifecycle(ctx, "synthetic", targets[0].ID, "restart", strings.Repeat("e", 32), func() bool { return true })
	}
	agentState.take()
	restart()
	before(agentState.take(), "/v1/deploy/restart-preview")
	// A failed remote restart names the files from the last deploy's grants.
	logged := &bytes.Buffer{}
	log.SetOutput(logged)
	agentState.files = `{"name":"db-password","status":"missing"}`
	agentState.take()
	restart()
	agentState.files = ""
	log.SetOutput(os.Stderr)
	if routes := agentState.take(); !slices.Contains(routes, "/v1/secrets/status") || slices.Contains(routes, "/v1/secrets/requirements") {
		t.Fatal("restart did not ask with recorded grants", routes)
	}
	if !strings.Contains(logged.String(), "remote restart: synthetic: Secret files on the target: db-password (missing)") {
		t.Fatal("restart failure not explained", logged.String())
	}
	for _, intent := range mustIntents(t, fs) {
		if err = fs.ResolveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	agentState.refuse = true
	out, err := restart()
	if err == nil || out.Submitted || !strings.Contains(err.Error(), "db-password") {
		t.Fatal("failed write did not block restart", out, err)
	}
	if routes := agentState.take(); slices.Contains(routes, "/v1/deploy/restart-preview") {
		t.Fatal(routes)
	}
	// A webhook Plan previews the captured branch, so it writes first too.
	agentState.refuse = true
	source, err := h.RunSourceAction(ctx, "synthetic", targets[0].ID, "plan", func() bool { return true })
	routes = agentState.take()
	if err == nil || !strings.Contains(err.Error(), "db-password") || source.Attempted || slices.Contains(routes, "/v1/deploy/preview") {
		t.Fatal("failed write did not block a remote plan", source, err, routes)
	}
	agentState.refuse = false
	h.RunSourceAction(ctx, "synthetic", targets[0].ID, "plan", func() bool { return true })
	before(agentState.take(), "/v1/deploy/preview")

	// The Git worker writes the captured commit's secrets before previewing it,
	// and leaves a commit whose write failed unattempted.
	next := *policy
	next.Phase = "ready"
	if err = fs.SwapRemoteGit("synthetic", policy.Source, policy, &next); err != nil {
		t.Fatal(err)
	}
	agentState.refuse = true
	h.pollGitStack(ctx, "synthetic")
	if after, _ := fs.Get("synthetic"); *after.RemoteGit != next {
		t.Fatalf("failed write consumed the commit: %+v", after.RemoteGit)
	}
	if routes = agentState.take(); slices.Contains(routes, "/v1/deploy/preview") {
		t.Fatal(routes)
	}
	agentState.refuse = false
	h.pollGitStack(ctx, "synthetic")
	before(agentState.take(), "/v1/deploy/preview")

	// A deploy whose source grants no secrets is still a record to restart from.
	agentState.none = true
	for _, intent := range mustIntents(t, fs) {
		if err = fs.ResolveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	current, _ := fs.Get("synthetic")
	settled := *current.RemoteGit
	settled.Phase, settled.Enabled = "disabled", false
	if err = fs.SwapRemoteGit("synthetic", settled.Source, current.RemoteGit, &settled); err != nil {
		t.Fatal(err)
	}
	page = stage()
	if created := send("POST", "/remote/deployment/create", url.Values{"id": {field(page, "id")}, "confirm": {"create"}}); !strings.Contains(created, "succeeded") {
		t.Fatal(created)
	}
	if required, err = manager.Store.Applied("synthetic", secretfiles.RemoteTarget("demo")); err != nil || required == nil || len(required) != 0 {
		t.Fatal("empty deploy not recorded", required, err)
	}
	for _, intent := range mustIntents(t, fs) {
		if err = fs.ResolveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	current, _ = fs.Get("synthetic")
	deployed := *policy
	deployed.Seen, deployed.Commit = current.RemoteGit.Seen, current.RemoteGit.Commit
	if err = fs.SwapRemoteGit("synthetic", policy.Source, current.RemoteGit, &deployed); err != nil {
		t.Fatal(err)
	}
	if targets, err = h.LifecycleTargets(ctx, "synthetic"); err != nil || len(targets) != 1 {
		t.Fatal(targets, err)
	}
	agentState.take()
	restart()
	if routes = agentState.take(); !slices.Contains(routes, "/v1/deploy/restart-preview") {
		t.Fatal("restart refused after a deploy without secrets", routes)
	}
	agentState.none = false

	// Prepared updates do not support secrets; the refusal is explicit.
	if err = h.refusePreparedSecrets("synthetic"); err == nil || !strings.Contains(err.Error(), "do not support stacks with managed secrets") {
		t.Fatal("prepared update allowed", err)
	}
	if err = h.refusePreparedSecrets("unbound"); err != nil && !strings.Contains(err.Error(), "bindings unavailable") {
		t.Fatal(err)
	}
	var page2 bytes.Buffer
	if err = deploymentView.Execute(&page2, deploymentPage{Status: &agentclient.DeploymentStatus{Stack: "synthetic", State: "failed", Effects: "none", Errors: []agentclient.StatusError{{Code: "SECRET_UNAVAILABLE", Message: "Secret configuration or source unavailable."}}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page2.String(), "run <code>dill secrets status</code> on the target") {
		t.Fatal("secret refusal not explained")
	}

	// Nothing recorded for the target: a start is refused rather than guessed.
	other := secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), fs))
	other.Providers = remoteProviders{}
	if err = other.Store.Set("synthetic", "db-password", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}); err != nil {
		t.Fatal(err)
	}
	h.EnableSecrets(other)
	fresh, _ := fs.Get("synthetic")
	ready := *fresh.RemoteGit
	ready.Phase, ready.Request, ready.DeploymentRequest, ready.DeploymentJournal = "succeeded", "", policy.DeploymentRequest, journal
	if err = fs.SwapRemoteGit("synthetic", ready.Source, fresh.RemoteGit, &ready); err != nil {
		t.Fatal(err)
	}
	targets, err = h.LifecycleTargets(ctx, "synthetic")
	if err != nil || len(targets) != 1 {
		t.Fatal(targets, err)
	}
	if _, err = restart(); err == nil || !strings.Contains(err.Error(), "no successful deploy to this target is recorded") {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(data, "managed-secrets", "bindings.json"))
	if err != nil || strings.Contains(string(stored), remoteSentinel) {
		t.Fatal("value persisted", err)
	}
}
