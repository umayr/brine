//go:build linux || darwin

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const diffPath = "/api/stacks/local/app/diff"

// diffHost is a host that deploys and plans drafts.
type diffHost struct {
	*hosttest.DeployHost
	mu     sync.Mutex
	drafts []*agentapi.PlanDraftBegin
	answer *agentapi.PlanDraftResponse
	failed error // of the plan
	down   error // of Describe
	// wait, when set, holds the plan until it is closed or the call ends, and
	// waiting is told that it began.
	wait, waiting chan struct{}
	ended         chan error
}

func (h *diffHost) Describe(ctx context.Context, in *agentapi.DescribeRequest, o ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	h.mu.Lock()
	down := h.down
	h.mu.Unlock()
	if down != nil {
		return nil, down
	}
	return h.DeployHost.Describe(ctx, in, o...)
}

type diffStream struct {
	grpc.ClientStream
	ctx context.Context
	h   *diffHost
}

func (s *diffStream) Send(m *agentapi.PlanDraftRequest) error {
	if begin := m.GetBegin(); begin != nil {
		s.h.mu.Lock()
		defer s.h.mu.Unlock()
		s.h.drafts = append(s.h.drafts, begin)
	}
	return nil
}

func (s *diffStream) CloseAndRecv() (*agentapi.PlanDraftResponse, error) {
	s.h.mu.Lock()
	wait, waiting, ended, answer, failed := s.h.wait, s.h.waiting, s.h.ended, s.h.answer, s.h.failed
	s.h.mu.Unlock()
	if wait != nil {
		waiting <- struct{}{}
		select {
		case <-wait:
		case <-s.ctx.Done():
			ended <- s.ctx.Err()
			return nil, s.ctx.Err()
		}
	}
	return answer, failed
}

func (h *diffHost) PlanDraft(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.PlanDraftRequest, agentapi.PlanDraftResponse], error) {
	return &diffStream{ctx: ctx, h: h}, nil
}

func (h *diffHost) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

func (h *diffHost) planned() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.drafts)
}

func planned(service, verb string, fields ...string) *agentapi.PlannedChange {
	c := &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "app-" + service, Service: service}}
	for _, name := range fields {
		c.Fields = append(c.Fields, &agentapi.PlannedField{Name: name, Before: "value-before", After: "value-after"})
	}
	return c
}

func planOf(changes ...*agentapi.PlannedChange) *agentapi.PlanDraftResponse {
	return &agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: &agentapi.DeployPlan{Changes: changes}}}
}

type diffFixture struct {
	*pushFixture
	draft *diffHost
}

func newDiffFixture(t *testing.T) *diffFixture {
	t.Helper()
	f := &diffFixture{pushFixture: newPushFixture(t)}
	f.draft = &diffHost{DeployHost: f.host, answer: planOf(planned("web", "recreate", "image"), planned("added", "create"), planned("gone", "keep"), planned("same", "none"))}
	f.s = remake(t, f.s, func(d *Deps) { d.Hosts.Local = f.draft })
	return f
}

type diffAnswer struct {
	Differs *bool `json:"differs_from_saved"`
	Files   []struct {
		Name, Status   string
		Added, Removed *int
		Why            string
	} `json:"files"`
	Changes []struct {
		Kind, Name, Service, Verb string
		Restarts                  []string
	} `json:"changes"`
	Unknown []string `json:"unknown"`
	Error   string   `json:"error"`
	Details []string `json:"details"`
}

func (a diffAnswer) files() (out []string) {
	for _, f := range a.Files {
		line := f.Status + " " + f.Name
		if f.Added != nil {
			line += fmt.Sprintf(" +%d -%d", *f.Added, *f.Removed)
		}
		if f.Why != "" {
			line += " (" + f.Why + ")"
		}
		out = append(out, line)
	}
	return out
}

func (a diffAnswer) changes() (out []string) {
	for _, c := range a.Changes {
		line := c.Kind + " " + c.Name + " " + c.Verb
		if len(c.Restarts) > 0 {
			line += " restarts " + strings.Join(c.Restarts, ",")
		}
		out = append(out, line)
	}
	return out
}

func diffOf(files map[string]string) []byte {
	encoded := map[string][]byte{}
	for name, text := range files {
		encoded[name] = []byte(text)
	}
	data, _ := json.Marshal(map[string]any{"files": encoded})
	return data
}

// send sends body to diffPath with token, and returns the answer's status.
func (f *diffFixture) send(token, path string, body []byte) (int, diffAnswer, string) {
	f.t.Helper()
	var header map[string]string
	if token != "" {
		header = map[string]string{"Authorization": "Bearer " + token}
	}
	code, _, said := f.ask(http.MethodPost, path, "", header, body)
	var out diffAnswer
	if err := json.Unmarshal([]byte(said), &out); err != nil {
		f.t.Fatalf("%d: not JSON: %s", code, said)
	}
	return code, out, said
}

// ok is a diff of files that must work.
func (f *diffFixture) ok(files map[string]string) (diffAnswer, string) {
	f.t.Helper()
	code, out, said := f.send(f.ownerToken, diffPath, diffOf(files))
	if code != http.StatusOK {
		f.t.Fatalf("%d: %s", code, said)
	}
	return out, said
}

func TestDiffAnswersWhatADeployWouldChange(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	saved := f.files()

	// Before a deploy, which files differ from it is not known.
	out, said := f.ok(saved)
	if out.Differs == nil || *out.Differs || out.Files != nil || !strings.Contains(said, `"files":null`) || !strings.Contains(strings.Join(out.Unknown, "\n"), "last deploy is not known") {
		t.Fatal(said)
	}
	want := []string{"container app-web recreate restarts web", "container app-added create", "container app-gone keep", "container app-same none"}
	if got := out.changes(); !slices.Equal(got, want) {
		t.Fatalf("changes %q, want %q", got, want)
	}
	if strings.Contains(said, "value-before") || strings.Contains(said, "value-after") {
		t.Fatal("a value of a field is told: ", said)
	}

	code, _, up := f.ask(http.MethodPost, "/api/stacks/local/app/up", "", map[string]string{"Authorization": "Bearer " + f.ownerToken}, nil)
	if code != http.StatusOK {
		t.Fatal(code, up)
	}
	out, said = f.ok(saved)
	if *out.Differs || out.Files == nil || len(out.Files) != 0 {
		t.Fatal(said)
	}

	next := maps.Clone(saved)
	next["compose.pkl"] = recipe("nginx:2")
	next["extra.conf"] = "a\nb\n"
	next["logo.bin"] = "\x00\xff"
	delete(next, "notes.conf")
	files := []string{"changed compose.pkl +1 -1", "added extra.conf +2 -0", "added logo.bin (Not text)", "removed notes.conf +0 -1"}
	out, said = f.ok(next)
	if !*out.Differs || !slices.Equal(out.files(), files) {
		t.Fatalf("%q, want %q: %s", out.files(), files, said)
	}

	// Saved and not deployed: the files are those of the deploy still.
	changed := maps.Clone(saved)
	changed["notes.conf"] = "one\ntwo\n"
	testutil.OK(t, f.s.Stacks.ReplaceFiles(f.id, "compose.pkl", changed))
	out, said = f.ok(changed)
	if *out.Differs || !slices.Equal(out.files(), []string{"changed notes.conf +1 -0"}) {
		t.Fatal(said)
	}
}

func TestDiffSaysWhatItCannotTell(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	const value = "value-of-a-variable"
	variables := f.s.Agent.Dill().Variables
	if err := variables.Set(f.id, "WHERE", value, false); err != nil {
		t.Fatal(err)
	}
	f.draft.answer = planOf(planned(value, "create"))
	out, said := f.ok(f.files())
	if strings.Contains(said, value) || len(out.Changes) != 1 || out.Changes[0].Name != "app-[redacted]" {
		t.Fatal("a variable's value is told: ", said)
	}
	if !strings.Contains(strings.Join(out.Unknown, "\n"), "did not make") {
		t.Fatal(said)
	}
}

// What a draft cannot tell of secret files is not said to stay as it is.
func TestDiffOfSecretFiles(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	schema, err := os.ReadFile("../../dill/dill.pkl")
	testutil.OK(t, err)
	uses := func(service, secrets string) string {
		return fmt.Sprintf("[%q] { image = \"nginx:1\"; secrets { %s } }\n", service, secrets)
	}
	files := map[string]string{"schema.pkl": string(schema), "notes.conf": "one\n",
		"compose.pkl": "amends \"schema.pkl\"\nname = \"app\"\nsecrets { \"db\"; \"key\" }\nservices {\n" +
			uses("stays", `["db"] {}`) + uses("remade", `["db"] {}`) + uses("newer", `["db"] {}`) + uses("other", `["key"] {}`) + "}\n"}
	answer := planOf(planned("stays", "none"), planned("remade", "recreate", "secret_files", "secret.db"),
		planned("newer", "recreate", "secret_files", "image"), planned("other", "none"), planned("plain", "none"))
	answer.GetPlan().UncheckedSecrets = []string{"db"}
	f.draft.answer = answer
	out, said := f.ok(files)
	want := []string{"container app-stays unknown", "container app-remade unknown", "container app-newer recreate restarts newer",
		"container app-other none", "container app-plain none"}
	if got := out.changes(); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q: %s", got, want, said)
	}
	notKnown := func(names string) bool {
		return slices.ContainsFunc(out.Unknown, func(note string) bool { return strings.HasSuffix(note, "is not known: "+names) })
	}
	if !notKnown("db") {
		t.Fatal(said)
	}

	// Brine writes a secret it manages before a deploy, and its value may have
	// changed since it last did.
	binding := &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app", Key: "key"}
	testutil.OK(t, f.s.secrets.Store.Set(f.id, "key", 0, "owner", binding))
	out, said = f.ok(files)
	want[3] = "container app-other unknown"
	if got := out.changes(); !slices.Equal(got, want) || !notKnown("db, key") {
		t.Fatalf("%q, want %q: %s", got, want, said)
	}
}

func TestWhoMayDiff(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	app, err := f.s.Stacks.Get(f.id)
	if err != nil {
		t.Fatal(err)
	}
	limited := func(name string, right auth.Right) string {
		t.Helper()
		limit := auth.Limit{Right: right, Stacks: []auth.BoundStack{{ID: app.ID, Name: app.Name, Made: app.CreatedAt}}}
		var secret string
		var err error
		f.asOwner(func(r *http.Request) { secret, err = f.authn.CreateLimitedToken(r, f.password, name, limit, time.Hour) })
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	body := diffOf(f.files())
	for name, token := range map[string]string{
		"a viewer":        f.token(t, "viewer", auth.RoleViewer),
		"a deployer":      f.token(t, "deployer", auth.RoleDeployer),
		"read":            limited("read", auth.RightRead),
		"plan":            limited("plan", auth.RightPlan),
		"deploy":          limited("deploy", auth.RightDeploy),
		"an agent":        f.proposeToken(t, "agent", "app"),
		"the metrics key": f.metricsKey,
	} {
		if code, out, said := f.send(token, diffPath, body); code != http.StatusForbidden || out.Error != auth.NotComparer {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
	for name, header := range map[string]map[string]string{
		"nothing":              nil,
		"the owner's password": {"Authorization": "Bearer " + f.password},
		"a wrong token":        {"Authorization": "Bearer brine_nothing"},
	} {
		if code, _, said := f.ask(http.MethodPost, diffPath, "", header, body); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
	// No session, with its CSRF token or without.
	for name, header := range map[string]map[string]string{
		"the owner's session": {"Cookie": f.owner.cookie.String(), "X-CSRF-Token": f.owner.csrf},
		"a session alone":     {"Cookie": f.owner.cookie.String()},
	} {
		if code, _, said := f.ask(http.MethodPost, diffPath, "", header, body); code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
	if f.draft.planned() != 0 {
		t.Fatal("something was planned")
	}
	for name, token := range map[string]string{"the API token": f.ownerToken, "an owner's token": f.token(t, "owner", auth.RoleOwner)} {
		if code, _, said := f.send(token, diffPath, body); code != http.StatusOK {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
}

// Without sign-in there is no token to show, and nothing is compared.
func TestNobodyComparesWithoutSignIn(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{Config: config.Default()})
	for _, token := range []string{"", "brine_nothing"} {
		r := fixtureRequest(http.MethodPost, diffPath, `{"files":{}}`)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%q: %d %s", token, w.Code, w.Body)
		}
	}
}

// heldAgents holds every stack: an agent's files that nobody has planned.
type heldAgents struct{ unreadableAgents }

func (heldAgents) AgentUnseen(store.StackID) (bool, error)    { return true, nil }
func (heldAgents) SourceMoved(store.StackID) (bool, error)    { return false, nil }
func (heldAgents) SourceRestored(store.StackID) (bool, error) { return false, nil }

func TestDiffRefuses(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	saved := f.files()
	with := func(name, text string) []byte {
		files := maps.Clone(saved)
		files[name] = text
		return diffOf(files)
	}
	many := maps.Clone(saved)
	for n := range 200 {
		many[fmt.Sprintf("f%d.conf", n)] = "x"
	}
	before := f.state()
	refused := func(name, path string, body []byte, status int, words ...string) {
		t.Helper()
		code, out, said := f.send(f.ownerToken, path, body)
		if code != status || out.Error == "" || out.Changes != nil {
			t.Errorf("%s: %d %s", name, code, said)
		}
		for _, word := range words {
			if !strings.Contains(said, word) {
				t.Errorf("%s: %q is not said: %s", name, word, said)
			}
		}
	}
	refused("not JSON", diffPath, []byte("x"), 400, `send {\"files\"`)
	refused("no files", diffPath, []byte(`{}`), 400)
	refused("a name outside", diffPath, with("../out.conf", "x"), 422, "../out.conf")
	refused("a secret's name", diffPath, with("server.pem", "x"), 422, "keys or passwords")
	refused("no entrypoint", diffPath, diffOf(map[string]string{"notes.conf": "one\n"}), 422, "entrypoint compose.pkl")
	refused("too many files", diffPath, diffOf(many), 422, "at most 128 files")
	refused("too large", diffPath, with("big.conf", strings.Repeat("x", 9<<20)), 413, "at most 128 files and 4 MiB")
	refused("binary Pkl", diffPath, with("other.pkl", "\x00"), 422, "which is text")
	refused("a recipe with errors", diffPath, with("compose.pkl", "amends \"schema.pkl\"\nnope =\n"), 422, "the recipe has errors", "compose.pkl:")
	refused("no such stack", "/api/stacks/local/nothing/diff", diffOf(saved), 404, "stack not found")

	testutil.Write(t, filepath.Join(testutil.Repo(t, f.s.Stacks, "fromgit"), "compose.pkl"), "// from a repository\n")
	if _, err := f.s.Stacks.CreateFromGit("fromgit", "", "fromgit", &store.GitSource{URL: "https://example.com/repo.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	refused("a stack from Git", "/api/stacks/local/fromgit/diff", diffOf(saved), 409, "Git repository")

	requests := f.s.deploys.Requests
	requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
	refused("a moving stack", diffPath, diffOf(saved), 409, hostdeploy.ErrStackMoving.Error())
	requests.Moving = hosttest.NotMoving
	agents := requests.Agents
	requests.Agents = heldAgents{}
	refused("a held stack", diffPath, diffOf(saved), 409, "agent")
	requests.Agents = unreadableAgents{}
	refused("a stack that cannot be told held", diffPath, diffOf(saved), 409)
	requests.Agents = agents
	if f.draft.planned() != 0 {
		t.Fatal("something was planned")
	}

	f.draft.set(func() { f.draft.down = errors.New("connection refused") })
	refused("a host that does not answer", diffPath, diffOf(saved), 502, "may not be answering")
	f.draft.set(func() { f.draft.down = status.Error(codes.DeadlineExceeded, "") })
	refused("a host that hangs", diffPath, diffOf(saved), 504, "did not answer in time")
	f.draft.set(func() {
		f.draft.down, f.draft.failed = nil, agentapi.NewError(agentapi.ReasonBusy, "planning another draft")
	})
	refused("a busy host", diffPath, diffOf(saved), 429)
	f.draft.set(func() {
		f.draft.failed = nil
		f.draft.answer = &agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Refusal{Refusal: &agentapi.Refusal{Reason: string(host.ReasonInvalidConfig), Detail: "no image"}}}
	})
	refused("a host that refuses", diffPath, diffOf(saved), 422, "the host refused the plan", "no image")
	if f.state() != before {
		t.Fatal("changed")
	}
}

// One diff is planned at a time, and a client that leaves ends the plan.
func TestDiffIsOneAtATimeAndEndsWithItsClient(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	body := diffOf(f.files())
	f.draft.set(func() {
		f.draft.wait, f.draft.waiting, f.draft.ended = make(chan struct{}), make(chan struct{}, 1), make(chan error, 1)
	})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	left := make(chan error, 1)
	go func() {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.url+diffPath, strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+f.ownerToken)
		res, err := http.DefaultClient.Do(r)
		if err == nil {
			res.Body.Close()
		}
		left <- err
	}()
	<-f.draft.waiting
	started := time.Now()
	code, out, said := f.send(f.ownerToken, diffPath, body)
	if code != http.StatusTooManyRequests || time.Since(started) > 5*time.Second || !strings.Contains(out.Error, "another draft") {
		t.Fatal(code, said)
	}
	leave()
	if err := <-left; err == nil {
		t.Fatal("the client was answered")
	}
	select {
	case <-f.draft.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the plan goes on")
	}
	f.draft.set(func() { f.draft.wait = nil })
	f.free(body)
}

// free waits until a diff is answered again.
func (f *diffFixture) free(body []byte) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		code, _, said := f.send(f.ownerToken, diffPath, body)
		if code == http.StatusOK {
			return
		}
		if code != http.StatusTooManyRequests || time.Now().After(deadline) {
			f.t.Fatal(code, said)
		}
	}
}

// draftingDill is the Dill of a real agent: it plans what it is given and counts
// on nothing else being asked of it.
type draftingDill struct {
	agenthost.Deployer
	plan func(context.Context, host.Request) (host.Plan, error)
}

func (d draftingDill) Info(context.Context) (host.Info, error) {
	return host.Info{Engine: host.Docker, EngineID: "docker:one"}, nil
}

func (d draftingDill) Plan(ctx context.Context, r host.Request) (host.Plan, error) {
	return d.plan(ctx, r)
}

// kept is everything under the folders, with what the files hold. The audit log
// is no part of it: a diff is recorded there.
func kept(t *testing.T, folders ...string) []string {
	t.Helper()
	var out []string
	for _, folder := range folders {
		walked := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case strings.Contains(filepath.Base(p), "audit"):
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			case !d.Type().IsRegular():
				out = append(out, p+" "+d.Type().String())
				return nil
			}
			data, err := os.ReadFile(p)
			out = append(out, fmt.Sprintf("%s %x", p, sha256.Sum256(data)))
			return err
		})
		testutil.OK(t, walked)
	}
	return out
}

// Through a real agent: nothing is left on Brine or on the host, whatever
// becomes of the diff.
func TestDiffLeavesNothingBehind(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f := newClassFixture(t)

	api := httptest.NewServer(enginefake.New())
	t.Cleanup(api.Close)
	reader, err := engine.NewDockerEngineWithHost("tcp://" + api.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	agentDir := t.TempDir()
	snapshots, binds := filepath.Join(agentDir, "snapshots"), filepath.Join(agentDir, "binds")
	for _, dir := range []string{snapshots, binds} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	answer := func(context.Context, host.Request) (host.Plan, error) { return host.Plan{}, nil }
	access := func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
	service := &agenthost.Service{Version: "test", Engine: reader, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Access: access}
	service.EnableDeploy(&agenthost.Deploying{Snapshots: snapshots, ShipBinds: true,
		Deployer: draftingDill{plan: func(ctx context.Context, r host.Request) (host.Plan, error) {
			mu.Lock()
			plan := answer
			mu.Unlock()
			return plan(ctx, r)
		}},
		BindRoot: func(string) (string, error) {
			t.Error("a diff makes the stack's folder")
			return "", errors.New("not for a draft")
		},
		BindPath: func(stack string) (string, error) { return filepath.Join(binds, stack), nil },
	})
	local, err := agentlink.ServeLocal(service, access, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(local.Close)
	f.s = remake(t, f.s, func(d *Deps) { d.Hosts.Local = local.Client() })
	f.s.Agent.Dill().InProcess = &host.ValidateOptions{PklPath: pkl}
	files := map[string]string{"compose.pkl": recipe("nginx:1"), "schema.pkl": proposeSchema}
	if _, err := f.s.Stacks.CreateFiles("", "app", "compose.pkl", files); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(f.s.router)
	t.Cleanup(server.Close)

	send := func(ctx context.Context, files map[string]string) (int, string, error) {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+diffPath, strings.NewReader(string(diffOf(files))))
		r.Header.Set("Authorization", "Bearer "+f.ownerToken)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		said, err := io.ReadAll(res.Body)
		return res.StatusCode, string(said), err
	}
	next := maps.Clone(files)
	next["compose.pkl"] = recipe("nginx:2")
	next["conf/site.conf"] = "listen 80;\n"
	before := kept(t, f.s.Config.DataDir, agentDir, temp)
	// The agent makes the folder that drafts arrive in, and keeps nothing there.
	before = append(before, filepath.Join(snapshots, ".incoming")+" d---------")
	unchanged := func(after string) {
		t.Helper()
		got := kept(t, f.s.Config.DataDir, agentDir, temp)
		slices.Sort(got)
		want := slices.Sorted(slices.Values(before))
		if !slices.Equal(got, want) {
			for _, line := range got {
				if !slices.Contains(want, line) {
					t.Errorf("after %s there is %s", after, line)
				}
			}
			for _, line := range want {
				if !slices.Contains(got, line) {
					t.Errorf("after %s it is gone: %s", after, line)
				}
			}
		}
		if records, err := f.s.deploys.Records("app"); err != nil || len(records) != 0 {
			t.Errorf("after %s: requests %v %v", after, records, err)
		}
	}
	set := func(plan func(context.Context, host.Request) (host.Plan, error)) {
		mu.Lock()
		defer mu.Unlock()
		answer = plan
	}

	var planned []string
	set(func(_ context.Context, r host.Request) (host.Plan, error) {
		text, err := os.ReadFile(filepath.Join(r.Recipe.Root, "conf", "site.conf"))
		planned = append(planned, fmt.Sprintf("%v %s %v", r.Draft, text, err))
		return host.Plan{Stack: r.Stack, Action: r.Action, Changes: []host.Change{{Verb: host.VerbCreate, Resource: host.Resource{Kind: host.Container, Name: "app-web", Service: "web"}}}}, nil
	})
	code, said, err := send(t.Context(), next)
	if err != nil || code != http.StatusOK || !strings.Contains(said, `"verb":"create"`) || !slices.Equal(planned, []string{"true listen 80;\n <nil>"}) {
		t.Fatal(code, said, err, planned)
	}
	unchanged("a diff")

	set(func(_ context.Context, r host.Request) (host.Plan, error) {
		return host.Plan{}, &host.Error{Reason: host.ReasonInvalidConfig, Detail: "cannot use " + r.Recipe.Root + "/compose.pkl"}
	})
	code, said, err = send(t.Context(), next)
	if err != nil || code != http.StatusUnprocessableEntity || !strings.Contains(said, "cannot use app/compose.pkl") || strings.Contains(said, agentDir) {
		t.Fatal(code, said, err)
	}
	unchanged("a host's refusal")

	next["compose.pkl"] = "nope =\n"
	if code, said, err = send(t.Context(), next); err != nil || code != http.StatusUnprocessableEntity {
		t.Fatal(code, said, err)
	}
	unchanged("a recipe's error")
	next["compose.pkl"] = recipe("nginx:2")

	began, ended := make(chan struct{}), make(chan error, 1)
	set(func(ctx context.Context, _ host.Request) (host.Plan, error) {
		close(began)
		<-ctx.Done()
		ended <- ctx.Err()
		return host.Plan{}, ctx.Err()
	})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	left := make(chan error, 1)
	go func() {
		_, _, err := send(ctx, next)
		left <- err
	}()
	<-began
	leave()
	<-left
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent plans on")
	}
	// The next diff is answered once the one that was left has given up both
	// turns, the host's after its folder is gone.
	set(func(_ context.Context, r host.Request) (host.Plan, error) {
		return host.Plan{Stack: r.Stack, Action: r.Action}, nil
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if code, said, err = send(t.Context(), next); err == nil && code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(code, said, err)
		}
	}
	unchanged("an aborted request")
}
