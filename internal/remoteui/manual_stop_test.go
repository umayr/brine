package remoteui

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
)

type manualStopFixture struct {
	t                                                                           *testing.T
	fs                                                                          *store.FSStore
	root                                                                        string
	row                                                                         targetregistry.Record
	reg                                                                         *targetregistry.Registry
	auth                                                                        *auth.Authenticator
	h                                                                           atomic.Pointer[Deployment]
	cookie                                                                      *http.Cookie
	csrf                                                                        string
	target                                                                      *httptest.Server
	sends, previews, gets, fences                                               atomic.Int32
	unsupported, capacity, wrongPrior, wrongAction, ambiguous, unknown, partial atomic.Bool
	request                                                                     atomic.Value
	refusal                                                                     atomic.Value // string: raw 409 body; empty means none
	refusalType                                                                 atomic.Value // string: Content-Type for the refusal
}

const stopJournal = "dddddddddddddddddddddddddddddddd"
const stopPrior = "cccccccccccccccccccccccccccccccc"
const stopSelection = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func newManualStopFixture(t *testing.T) *manualStopFixture {
	t.Helper()
	f := &manualStopFixture{t: t, root: t.TempDir()}
	var err error
	f.fs, err = store.NewFSStore(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.fs.Create("synthetic", "synthetic-source"); err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	pub := key.Public().(ed25519.PublicKey)
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	deploy := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	const socket = "unix:///run/docker.sock"
	const engine = "11111111-1111-4111-8111-111111111111"
	const epoch = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	raw, err := os.ReadFile("../dill/testdata/dill-0.26.0/preflight/preview-up-config-noop.json")
	var fixture struct{ Stdout map[string]any }
	if err != nil || json.Unmarshal(raw, &fixture) != nil {
		t.Fatal("invalid preview fixture", err)
	}
	plan := fixture.Stdout
	plan["operation"], plan["stack"], plan["selectionDigest"] = "stop", "synthetic", stopSelection
	plan["target"].(map[string]any)["endpointDigest"] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))
	for _, v := range plan["resources"].([]any) {
		r := v.(map[string]any)
		r["action"] = "retain"
		if r["kind"] == "container" {
			r["action"] = "stop"
		}
	}
	f.target = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := deploy
		if r.URL.Path == "/v1/session" || r.URL.Path == "/v1/capabilities" {
			expected = token
		}
		if r.Header.Get("Authorization") != "Bearer "+expected {
			t.Error("missing fixture authority")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/session":
			var q struct{ Nonce string }
			if json.NewDecoder(r.Body).Decode(&q) != nil {
				t.Error("invalid challenge")
				return
			}
			p := agentclient.Proof{AgentID: fmt.Sprintf("%x", sha256.Sum256(pub)), AgentPublicKey: base64.RawURLEncoding.EncodeToString(pub), EngineID: engine, Generation: 1, EngineKind: "docker", EngineSocket: socket, DaemonID: "daemon", Epoch: epoch, Nonce: q.Nonce}
			msg, _ := agentclient.SessionBytes(p)
			p.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, msg))
			data, _ := json.Marshal(p)
			fmt.Fprintf(w, `{"version":"brine.agent.read/1","requestId":%q,"data":%s}`, r.Header.Get("X-Request-Id"), data)
		case "/v1/capabilities":
			grants := `["journal","stop-preview","stop","status","fence"]`
			if f.unsupported.Load() {
				grants = `["journal","status"]`
			}
			fmt.Fprintf(w, `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"],"deployment_grants":%s}`, grants)
		case "/v1/deploy/journal":
			w.Header().Set("X-Dill-Journal-Id", stopJournal)
			fmt.Fprintf(w, `{"journalId":%q}`, stopJournal)
		case "/v1/deploy/stop-preview":
			f.previews.Add(1)
			var q map[string]string
			if json.NewDecoder(r.Body).Decode(&q) != nil || len(q) != 1 || q["stack"] != "synthetic" || r.Header.Get("X-Dill-Journal-Id") != stopJournal {
				t.Error("preview lost journal/stack")
			}
			prior := stopPrior
			if f.wrongPrior.Load() {
				prior = strings.Repeat("9", 32)
			}
			w.Header().Set("X-Dill-Journal-Id", stopJournal)
			w.Header().Set("X-Dill-Deployment-Mode", "stop")
			w.Header().Set("X-Dill-Prior-Request", prior)
			if f.capacity.Load() {
				w.Header().Set("X-Dill-Journal-Capacity", "low")
			}
			json.NewEncoder(w).Encode(plan)
		case "/v1/deploy/stop":
			f.sends.Add(1)
			var q map[string]string
			if json.NewDecoder(r.Body).Decode(&q) != nil || len(q) != 5 || q["stack"] != "synthetic" || q["confirm"] != "stop" || q["selectionDigest"] != stopSelection || q["priorRequestId"] != stopPrior || r.Header.Get("X-Dill-Journal-Id") != stopJournal {
				t.Error("send lost reviewed Stop binding")
			}
			reopened, e := store.NewFSStore(f.root)
			if e != nil {
				t.Error(e)
				w.WriteHeader(500)
				return
			}
			intent, e := reopened.GetManualIntent(q["requestId"])
			if e != nil || intent.Resolved || intent.Mode != "stop" || intent.Journal != stopJournal || intent.Selection != stopSelection || intent.PriorRequest != stopPrior {
				t.Error("Stop sent before durable exact intent")
			}
			f.request.Store(q["requestId"])
			if body, _ := f.refusal.Load().(string); body != "" {
				ct, _ := f.refusalType.Load().(string)
				w.Header().Set("X-Dill-Journal-Id", stopJournal)
				w.Header().Set("Content-Type", ct)
				w.WriteHeader(409)
				fmt.Fprint(w, body)
				return
			}
			if f.ambiguous.Load() {
				w.WriteHeader(502)
				return
			}
			f.status(w, q["requestId"])
		case "/v1/deploy/fence":
			f.fences.Add(1)
			var q map[string]string
			json.NewDecoder(r.Body).Decode(&q)
			if q["stack"] != "synthetic" || q["confirm"] != "fence-if-unadmitted" || r.Header.Get("X-Dill-Journal-Id") != stopJournal {
				t.Error("wrong recovery fence")
			}
			f.status(w, q["requestId"])
		default:
			id, _ := f.request.Load().(string)
			if id == "" || r.URL.Path != "/v1/deploy/operations/"+id || r.Method != "GET" || r.Header.Get("X-Dill-Journal-Id") != stopJournal {
				t.Errorf("unexpected fixture request %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			f.gets.Add(1)
			f.status(w, id)
		}
	}))
	t.Cleanup(f.target.Close)
	pin := sha256.Sum256(f.target.Certificate().Raw)
	bundle := fmt.Sprintf(`{"version":1,"certificateSha256":%q,"token":%q,"agentPublicKey":%q,"engineId":%q,"generation":1,"engineKind":"docker","engineSocket":%q,"daemonId":"daemon"}`, hex.EncodeToString(pin[:]), token, hex.EncodeToString(pub), engine, socket)
	f.reg, err = targetregistry.Open(filepath.Join(t.TempDir(), "targets"))
	if err != nil {
		t.Fatal(err)
	}
	f.row = targetregistry.Record{ID: "demo", Revision: 1, HTTPSAddress: strings.TrimPrefix(f.target.URL, "https://"), HTTPSPairing: targetregistry.PairingSecret(bundle)}
	if err = f.reg.AddContext(context.Background(), f.row, f.row); err != nil {
		t.Fatal(err)
	}
	f.auth, err = auth.New(auth.Config{User: "admin", Password: "synthetic-password"})
	if err != nil {
		t.Fatal(err)
	}
	f.reopen()
	t.Cleanup(func() { f.h.Load().Close() })
	seed := store.ManualDeploymentIntent{Host: "demo", Target: targetDigest(f.row), Stack: "synthetic", Mode: "create", Request: stopPrior, Journal: stopJournal, Selection: stopSelection, Stage: strings.Repeat("1", 32), Manifest: strings.Repeat("2", 64)}
	if err = f.fs.SaveManualIntent(seed); err != nil {
		t.Fatal(err)
	}
	if err = f.fs.ResolveManualIntent(seed); err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=synthetic-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	f.auth.HandleLogin(login, req)
	f.cookie = login.Result().Cookies()[0]
	f.csrf = f.field(f.invoke("GET", deployPath+"?host=demo", nil), "_csrf")
	return f
}

func (f *manualStopFixture) reopen() {
	f.t.Helper()
	fs, err := store.NewFSStore(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	h, err := NewDeployment(f.auth, f.reg, fs)
	if err != nil {
		f.t.Fatal(err)
	}
	h.SetDeploymentCredentials(testDeploymentCredentials(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))))
	if old := f.h.Swap(h); old != nil {
		old.Close()
	}
}
func (f *manualStopFixture) status(w http.ResponseWriter, id string) {
	w.Header().Set("X-Dill-Journal-Id", stopJournal)
	state, effects, op := "succeeded", "complete", "op_"+id
	if f.unknown.Load() {
		state, effects, op = "unknown", "unknown", ""
	}
	if f.partial.Load() {
		state, effects = "failed", "partial"
	}
	action := "stop"
	if f.wrongAction.Load() {
		action = "restart"
	}
	fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":%q,"effects":%q,"operationId":%q,"action":%q}`, id, state, effects, op, action)
}
func (f *manualStopFixture) invoke(method, path string, values url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
	req.AddCookie(f.cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	f.h.Load().Protected().ServeHTTP(w, req)
	return w
}
func (f *manualStopFixture) field(w *httptest.ResponseRecorder, name string) string {
	f.t.Helper()
	m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if len(m) != 2 {
		f.t.Fatalf("missing %s: HTTP%d %s", name, w.Code, w.Body.String())
	}
	return m[1]
}
func (f *manualStopFixture) preview() *httptest.ResponseRecorder {
	return f.invoke("POST", deployPath+"/stop-preview", url.Values{"_csrf": {f.csrf}, "host": {"demo"}, "stack": {"synthetic"}})
}
func (f *manualStopFixture) submit(id string) *httptest.ResponseRecorder {
	return f.invoke("POST", deployPath+"/create", url.Values{"_csrf": {f.csrf}, "id": {id}, "confirm": {"stop"}})
}

func TestManualStopReviewAndRecovery(t *testing.T) {
	f := newManualStopFixture(t)
	p := f.preview()
	id := f.field(p, "id")
	if !strings.Contains(p.Body.String(), "Stop stack") || f.sends.Load() != 0 {
		t.Fatal("preview sent Stop or mislabeled review")
	}
	f.ambiguous.Store(true)
	if w := f.submit(id); w.Code != 200 || !strings.Contains(w.Body.String(), "Stop not confirmed") {
		t.Fatalf("missing ambiguity: %d %s", w.Code, w.Body.String())
	}
	if w := f.submit(id); w.Code != 409 || f.sends.Load() != 1 {
		t.Fatal("duplicate Stop replayed")
	}
	f.reopen()
	if w := f.preview(); w.Code != 409 {
		t.Fatal("unresolved Stop did not fence new review")
	}
	f.unknown.Store(true)
	w := f.invoke("GET", deployPath+"?host=demo&id="+id, nil)
	if !strings.Contains(w.Body.String(), "State unknown") || f.sends.Load() != 1 {
		t.Fatal("reopened original unknown hidden or replayed")
	}
	f.wrongAction.Store(true)
	if w = f.invoke("GET", deployPath+"?host=demo&id="+id, nil); !strings.Contains(w.Body.String(), "Status unavailable") {
		t.Fatal("mismatched action displayed as original Stop")
	}
	f.wrongAction.Store(false)
	recover := func() *httptest.ResponseRecorder {
		return f.invoke("POST", deployPath+"/recover", url.Values{"_csrf": {f.csrf}, "host": {"demo"}, "id": {id}, "confirm": {"check-and-fence"}})
	}
	if w = recover(); !strings.Contains(w.Body.String(), "Outcome remains unresolved") {
		t.Fatal("unknown recovery cleared fence")
	}
	intent, _ := f.fs.GetManualIntent(id)
	if intent.Resolved {
		t.Fatal("unknown resolved")
	}
	f.unknown.Store(false)
	f.partial.Store(true)
	w = recover()
	intent, _ = f.fs.GetManualIntent(id)
	if intent.Resolved || !strings.Contains(w.Body.String(), "stack remains blocked") {
		t.Fatal("partial Stop was cleared")
	}
	f.partial.Store(false)
	if w = recover(); strings.Contains(w.Body.String(), "stack remains blocked") || !strings.Contains(w.Body.String(), "State succeeded") {
		t.Fatal("exact manual terminal result not reconciled", w.Body.String())
	}
	intent, _ = f.fs.GetManualIntent(id)
	if !intent.Resolved || f.sends.Load() != 1 {
		t.Fatal("terminal recovery did not settle exact intent without replay")
	}
}

func TestManualStopDenials(t *testing.T) {
	for _, name := range []string{"csrf", "unauthenticated", "unsupported", "capacity", "wrong-prior", "unreadable", "unknown-stack", "protected", "history", "source-replaced", "credential-rotated", "git-overlap", "forged-confirmation", "target-replaced", "expired", "protected-after-review", "intent-save-failure", "other-session"} {
		t.Run(name, func(t *testing.T) {
			f := newManualStopFixture(t)
			switch name {
			case "unauthenticated":
				r := httptest.NewRequest("POST", deployPath+"/stop-preview", strings.NewReader("host=demo&stack=synthetic"))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				w := httptest.NewRecorder()
				f.h.Load().Protected().ServeHTTP(w, r)
				if w.Code < 300 || f.previews.Load() != 0 || f.sends.Load() != 0 {
					t.Fatal("unauthenticated Stop accepted")
				}
				return
			case "csrf":
				if w := f.invoke("POST", deployPath+"/stop-preview", url.Values{"host": {"demo"}, "stack": {"synthetic"}}); w.Code != 403 {
					t.Fatal("missing CSRF accepted")
				}
				return
			case "unsupported":
				f.unsupported.Store(true)
			case "capacity":
				f.capacity.Store(true)
			case "wrong-prior":
				f.wrongPrior.Store(true)
			case "unreadable":
				f.h.Load().stacks = overlapErrorStore{StackStore: f.fs, err: fmt.Errorf("unreadable")}
			case "unknown-stack":
				w := f.invoke("POST", deployPath+"/stop-preview", url.Values{"_csrf": {f.csrf}, "host": {"demo"}, "stack": {"unknown"}})
				if w.Code != 409 {
					t.Fatal("unknown local source accepted")
				}
				return
			case "protected":
				f.h.Load().SetLegacyGuard(func(context.Context, string, func()) error { return fmt.Errorf("protected") })
			case "history":
				f.h.Load().history = &attendedHistory{}
			}
			p := f.preview()
			submitDenial := map[string]bool{"source-replaced": true, "credential-rotated": true, "git-overlap": true, "forged-confirmation": true, "target-replaced": true, "expired": true, "protected-after-review": true, "intent-save-failure": true, "other-session": true}
			if submitDenial[name] {
				id := f.field(p, "id")
				switch name {
				case "target-replaced", "expired":
					h := f.h.Load()
					h.mu.Lock()
					review := h.pending[id]
					if name == "expired" {
						review.Expiry = time.Now().Add(-time.Second)
					} else {
						review.TargetDigest = strings.Repeat("0", 64)
					}
					h.pending[id] = review
					h.mu.Unlock()
				case "protected-after-review":
					f.h.Load().SetLegacyGuard(func(context.Context, string, func()) error { return fmt.Errorf("protected") })
				case "intent-save-failure":
					f.h.Load().stacks = refusingStopStore{f.fs}
				case "other-session":
					login := httptest.NewRecorder()
					req := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=synthetic-password"))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					f.auth.HandleLogin(login, req)
					f.cookie = login.Result().Cookies()[0]
					f.csrf = f.field(f.invoke("GET", deployPath+"?host=demo", nil), "_csrf")
				case "source-replaced":
					f.h.Load().stacks = overlapErrorStore{StackStore: f.fs, stack: &store.Stack{Name: "synthetic", PklPath: "replacement"}}
				case "credential-rotated":
					f.h.Load().SetDeploymentCredentials(testDeploymentCredentials(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32))))
				case "git-overlap":
					s, _ := f.fs.Get("synthetic")
					s.RemoteGit = &store.RemoteGitPolicy{Enabled: true}
					f.h.Load().stacks = overlapErrorStore{StackStore: f.fs, stack: s}
				case "forged-confirmation":
					p = f.invoke("POST", deployPath+"/create", url.Values{"_csrf": {f.csrf}, "id": {id}, "confirm": {"remove"}})
					if p.Code != 409 {
						t.Fatal("forged confirmation accepted")
					}
					return
				}
				p = f.submit(id)
			}
			if p.Code != 409 || f.sends.Load() != 0 {
				t.Fatalf("denial failed HTTP%d sends=%d %s", p.Code, f.sends.Load(), p.Body.String())
			}
		})
	}
}

type refusingStopStore struct{ *store.FSStore }

func (s refusingStopStore) SaveManualIntent(store.ManualDeploymentIntent) error {
	return store.ErrManualIntent
}

func TestManualStopBrowserWorkflow(t *testing.T) {
	module := os.Getenv("BRINE_MANUAL_STOP_BROWSER_MODULE")
	if module == "" {
		t.Skip("set BRINE_MANUAL_STOP_BROWSER_MODULE to local Playwright for synthetic browser qualification")
	}
	f := newManualStopFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", f.auth.HandleLogin)
	mux.HandleFunc("/fixture/reopen", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		f.reopen()
		w.WriteHeader(204)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { f.h.Load().Protected().ServeHTTP(w, r) })
	server := httptest.NewServer(mux)
	defer server.Close()
	cmd := exec.Command("node", "../../scripts/verify-managed-stop.cjs", server.URL)
	cmd.Env = append(os.Environ(), "BRINE_MANUAL_STOP_BROWSER_MODULE="+module)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("synthetic browser: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if f.sends.Load() != 1 || f.gets.Load() == 0 {
		t.Fatal("browser did not perform one Stop and exact status read")
	}
}
