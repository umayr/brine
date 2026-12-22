package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// TestPairedWebhookDeploys runs webhook-triggered deploys, a Git sync followed by
// a deploy, and the refusal while a request is unresolved, against a real agent
// and Dill's host package on a throwaway engine.
//
// Set BRINE_DEPLOY_TEST_HOST to the engine's API address (tcp://127.0.0.1:2375)
// and have pkl and git on the path. Set BRINE_DEPLOY_TEST_DILL_DIR to Dill's
// module folder (go list -m -f '{{.Dir}}' github.com/umayr/dill). It deploys alpine:3.22 under stacks named
// b4d-<random> and removes what it made.
func TestPairedWebhookDeploys(t *testing.T) {
	address := os.Getenv("BRINE_DEPLOY_TEST_HOST")
	if address == "" {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a throwaway engine")
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	short, err := os.MkdirTemp("", "b4d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	socket := pairedProxy(t, filepath.Join(short, "e.sock"), strings.TrimPrefix(address, "tcp://"))
	folders := map[string]string{}
	for _, name := range []string{"state", "secrets", "pkl", "snapshots"} {
		folders[name] = filepath.Join(short, name)
		if err := os.Mkdir(folders[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	opened, err := host.Open(t.Context(), host.Options{Engine: host.Docker, Socket: "unix://" + socket, StateDir: folders["state"], SecretsDir: folders["secrets"], PklPath: pkl, PklCacheDir: folders["pkl"]})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	manager, err := hosts.Open(t.TempDir(), "image", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	brine := httptest.NewServer(manager)
	t.Cleanup(brine.Close)
	t.Cleanup(manager.Close)
	join, err := manager.CreateJoin(t.Context(), hosts.JoinRequest{Name: "host", Access: agentapi.Access_ACCESS_DEPLOY, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: brine.URL})
	if err != nil {
		t.Fatal(err)
	}
	link, err := agentlink.OpenAgent(t.TempDir(), regexp.MustCompile(`BRINE_JOIN=(\S+)`).FindStringSubmatch(join.Command)[1], t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	local, err := engine.NewDockerEngineWithHost(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	service := &agenthost.Service{Version: "test", Engine: local, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Access: link.Access}
	service.EnableDeploy(&agenthost.Deploying{Deployer: opened, Snapshots: folders["snapshots"]})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = link.Run(ctx, service) }()
	t.Cleanup(func() { stop(); <-ended })
	var hostID string
	for deadline := time.Now().Add(20 * time.Second); hostID == ""; time.Sleep(50 * time.Millisecond) {
		if l := manager.List(); len(l) == 1 && l[0].Connected {
			hostID = l[0].ID
		} else if time.Now().After(deadline) {
			t.Fatal("the host did not connect")
		}
	}

	schemaDir := os.Getenv("BRINE_DEPLOY_TEST_DILL_DIR")
	if schemaDir == "" {
		if _, err := exec.LookPath("go"); err != nil {
			t.Skip("go is not on the path, and it finds Dill's schema")
		}
		out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
		if err != nil {
			t.Fatal(err)
		}
		schemaDir = strings.TrimSpace(string(out))
	}
	schema, err := os.ReadFile(filepath.Join(schemaDir, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	s, st, _, _ := dispatcherServer(t)
	s.EnableHosts(manager, manager)
	s.configureWebhookProducers()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.webhooks.RunTriggers(runCtx, s.webhookDispatcher)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	plain, gitName := "b4d-plain-"+suffix, "b4d-git-"+suffix
	t.Cleanup(func() { removeStackResources(t, address, plain, gitName) })
	project := func(secs string) string {
		return fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = \"docker\"\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", %q)\n    }\n  }\n}\n", secs)
	}

	// A workspace stack.
	if _, err := st.Create(plain, project("3600")); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFile(plain, "dill.pkl", string(schema)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost(plain, hostID); err != nil {
		t.Fatal(err)
	}
	// A Git stack, with an origin on this machine.
	home := t.TempDir()
	origin := filepath.Join(t.TempDir(), "origin")
	runGit := func(args ...string) {
		t.Helper()
		base := []string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.file.allow=always", "-c", "user.name=fixture", "-c", "user.email=fixture@example.test"}
		cmd := exec.Command("git", append(base, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	commit := func(secs, message string) {
		if err := os.WriteFile(filepath.Join(origin, "compose.pkl"), []byte(project(secs)), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit("-C", origin, "add", ".")
		runGit("-C", origin, "commit", "-m", message)
	}
	runGit("init", "-b", "main", origin)
	if err := os.WriteFile(filepath.Join(origin, "dill.pkl"), schema, 0o600); err != nil {
		t.Fatal(err)
	}
	commit("3600", "first")
	repo, err := st.RepoDir(gitName)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(repo), 0o700)
	runGit("clone", origin, repo)
	if _, err := st.CreateFromGit(gitName, &store.GitSource{URL: origin, Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost(gitName, hostID); err != nil {
		t.Fatal(err)
	}

	hookFor := func(stackName, action string) (id, key string) {
		stack, _ := st.Get(stackName)
		tr, k, err := s.webhooks.SaveTrigger(runCtx, webhooks.Trigger{Name: stackName + "-" + action, StackID: webhookStackID(stack), TargetID: hostTargetID(hostID), Action: action, Enabled: true})
		if err != nil {
			t.Fatalf("%s %s: %v", stackName, action, err)
		}
		return tr.ID, k
	}
	n := 0
	fire := func(id, key string) webhooks.IncomingRequest {
		t.Helper()
		n++
		body := fmt.Sprintf(`{"id":"paired-%d"}`, n)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r := httptest.NewRequest("POST", "/hooks/"+id, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Brine-Timestamp", ts)
		r.Header.Set("Brine-Signature", webhooks.Sign([]byte(key), ts, []byte(body)))
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatalf("accept: %d %s", w.Code, w.Body.String())
		}
		for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
			rows, err := s.webhooks.Requests(runCtx, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.IdempotencyKey == fmt.Sprintf("paired-%d", n) && row.Status != "accepted" && row.Status != "running" {
					return row
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("not finished: %+v", rows)
			}
		}
	}
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	command := func(stackName string) string {
		list, err := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stackName))})
		if err != nil || len(list) != 1 {
			t.Fatalf("%s containers: %d %v", stackName, len(list), err)
		}
		info, err := docker.ContainerInspect(t.Context(), list[0].ID)
		if err != nil || info.State == nil || !info.State.Running {
			t.Fatalf("%s is not running: %v", stackName, err)
		}
		return strings.Join(info.Config.Cmd, " ")
	}

	// Webhook-triggered deploy of a workspace stack.
	deployID, deployKey := hookFor(plain, "deploy")
	if row := fire(deployID, deployKey); row.Status != "completed" || row.Outcome != "success" {
		t.Fatalf("webhook deploy: %+v", row)
	}
	if got := command(plain); got != "sleep 3600" {
		t.Fatalf("command: %q", got)
	}
	recs := records(t, s)
	_ = recs
	plainRecs, _ := hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys")).List(plain)
	if len(plainRecs) != 1 || plainRecs[0].Outcome != "succeeded" || !strings.HasPrefix(plainRecs[0].Actor, "webhook: ") {
		t.Fatalf("records: %+v", plainRecs)
	}

	// A Git-triggered deploy: a new commit, a sync trigger, then a deploy trigger.
	syncID, syncKey := hookFor(gitName, "git-sync")
	gitDeployID, gitDeployKey := hookFor(gitName, "deploy")
	if row := fire(gitDeployID, gitDeployKey); row.Status != "completed" || row.Outcome != "success" {
		t.Fatalf("first git deploy: %+v", row)
	}
	if got := command(gitName); got != "sleep 3600" {
		t.Fatalf("git command: %q", got)
	}
	commit("3601", "second")
	if row := fire(syncID, syncKey); row.Status != "completed" || row.Outcome != "success" {
		t.Fatalf("git sync: %+v", row)
	}
	if got := command(gitName); got != "sleep 3600" {
		t.Fatalf("a sync deployed: %q", got)
	}
	if row := fire(gitDeployID, gitDeployKey); row.Status != "completed" || row.Outcome != "success" {
		t.Fatalf("second git deploy: %+v", row)
	}
	if got := command(gitName); got != "sleep 3601" {
		t.Fatalf("git command after sync and deploy: %q", got)
	}

	// An unresolved request: left as a crash leaves it, saved as sending. The
	// next run is refused, sends nothing and plans nothing.
	hs := hostdeploy.NewStore(filepath.Join(s.cfg.DataDir, "host-deploys"))
	before, _ := hs.List(plain)
	id, err := hostdeploy.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	stuck := *before[0]
	stuck.RequestID, stuck.State, stuck.Outcome, stuck.Result, stuck.Reason, stuck.CreatedAt = id, hostdeploy.StateSending, "", nil, "", time.Now().UTC()
	if err := hs.Save(&stuck); err != nil {
		t.Fatal(err)
	}
	if row := fire(deployID, deployKey); row.Status != "rejected" || row.Reason != "unresolved_request" {
		t.Fatalf("while unresolved: %+v", row)
	}
	after, _ := hs.List(plain)
	if len(after) != len(before)+1 {
		t.Fatalf("a refused run left records: %d -> %d", len(before), len(after))
	}
	// Every run is in the journal once, with the host as its target, and the
	// refusal says why.
	syncs, refused := 0, 0
	for _, e := range journalEvents(t, s) {
		if e.Target.Kind != "host" || e.Target.ID != hostTargetID(hostID) {
			t.Fatalf("journal target: %+v", e)
		}
		if e.Action == "git-sync" {
			syncs++
		}
		if e.Type == "operation.rejected" && e.Reason == "unresolved_request" {
			refused++
		}
	}
	if syncs != 1 || refused != 1 {
		t.Fatalf("journal: %d syncs, %d refusals", syncs, refused)
	}
	// Dill has never heard of it, so it can be fenced; then the stack runs again.
	svc := hostdeploy.New(manager, hs, nil)
	if _, err := svc.Fence(t.Context(), plain, id); err != nil {
		t.Fatal(err)
	}
	if row := fire(deployID, deployKey); row.Status != "completed" || row.Outcome != "success" {
		t.Fatalf("after fencing: %+v", row)
	}

	// The API's one-call stop and down of the same host stack, as the owner's
	// token would run them.
	states := func() []string {
		list, err := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+plain))})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.State)
		}
		return out
	}
	if got := states(); len(got) != 1 || got[0] != "running" {
		t.Fatalf("before the API stop: %v", got)
	}
	// Through the real router: no credentials is refused and sends nothing.
	call := func(action, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/stacks/"+plain+"/"+action, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	if w := call("stop", ""); w.Code != 401 && w.Code != 302 && w.Code != 403 {
		t.Fatalf("stop without credentials: %d", w.Code)
	}
	if got := states(); len(got) != 1 || got[0] != "running" {
		t.Fatalf("an unauthenticated stop reached the host: %v", got)
	}
	for action, want := range map[string]string{"stop": "exited", "down": ""} {
		w := call(action, "fixture-token")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:done] "+action+" complete") {
			t.Fatalf("API %s: %d %s", action, w.Code, w.Body.String())
		}
		got := states()
		if (want == "" && len(got) != 0) || (want != "" && (len(got) != 1 || got[0] != want)) {
			t.Fatalf("after API %s: %v", action, got)
		}
	}
}

func pairedProxy(t *testing.T, socket, to string) string {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return socket
}

func removeStackResources(t *testing.T, address string, stacks ...string) {
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		return
	}
	defer docker.Close()
	for _, stack := range stacks {
		match := filters.NewArgs(filters.Arg("label", "dill.stack="+stack))
		list, _ := docker.ContainerList(context.Background(), container.ListOptions{All: true, Filters: match})
		for _, c := range list {
			_ = docker.ContainerRemove(context.Background(), c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
		}
		nets, _ := docker.NetworkList(context.Background(), network.ListOptions{Filters: match})
		for _, n := range nets {
			_ = docker.NetworkRemove(context.Background(), n.ID)
		}
	}
}
