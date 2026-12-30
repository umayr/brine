package hostdeploy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// stays is a next run that has not ended when it is looked at again.
const stays = -2

// jobEngine is just enough of Docker's API for Dill to run jobs: no daemon is
// involved. exits says how the next run of a job ends: an exit code, or -1 for
// one whose exit is never known, or stays. What is under "" is for services.
type jobEngine struct {
	mu         sync.Mutex
	exits      map[string]int
	containers map[string]*jobContainer // by name
	networks   map[string]map[string]string
	volumes    map[string]map[string]string
	started    []string
	next       int
}

type jobContainer struct {
	id, name, status string
	exit             int
	labels           map[string]string
}

func newJobEngine() *jobEngine {
	return &jobEngine{exits: map[string]int{}, containers: map[string]*jobContainer{}, networks: map[string]map[string]string{}, volumes: map[string]map[string]string{}}
}

func (f *jobEngine) set(job string, exit int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exits[job] = exit
}

func (f *jobEngine) runs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.started)
}

var apiVersionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func (f *jobEngine) find(ref string) *jobContainer {
	for _, c := range f.containers {
		if c.id == ref || c.name == ref {
			return c
		}
	}
	return nil
}

func (f *jobEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := apiVersionPrefix.ReplaceAllString(r.URL.Path, "")
	w.Header().Set("Api-Version", "1.45")
	w.Header().Set("Content-Type", "application/json")
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	missing := func() { answer(404, map[string]string{"message": "No such object"}) }
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/_ping":
		_, _ = io.WriteString(w, "OK")
	case path == "/version":
		answer(200, map[string]any{"Version": "27.3.1", "ApiVersion": "1.45", "Os": "linux", "Arch": "amd64"})
	case path == "/info":
		answer(200, map[string]any{"ID": "job-engine", "DockerRootDir": "/var/lib/docker", "ServerVersion": "27.3.1", "OSType": "linux", "Architecture": "x86_64"})
	case path == "/containers/json":
		list := []any{}
		for _, c := range f.containers {
			list = append(list, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Labels": c.labels, "State": c.status, "Image": "job:1", "ImageID": "sha256:" + strings.Repeat("1", 64)})
		}
		answer(200, list)
	case path == "/containers/create":
		var body struct{ Labels map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.next++
		c := &jobContainer{id: fmt.Sprintf("%064x", f.next), name: r.URL.Query().Get("name"), status: "created", labels: body.Labels}
		f.containers[c.name] = c
		answer(201, map[string]any{"Id": c.id})
	case parts[0] == "containers" && len(parts) >= 2:
		c := f.find(parts[1])
		switch {
		case c == nil:
			missing()
		case r.Method == http.MethodDelete:
			delete(f.containers, c.name)
			w.WriteHeader(204)
		case parts[len(parts)-1] == "json":
			now := time.Now().UTC().Format(time.RFC3339Nano)
			answer(200, map[string]any{"Id": c.id, "Name": "/" + c.name, "Image": "sha256:" + strings.Repeat("1", 64),
				"State":  map[string]any{"Status": c.status, "Running": c.status == "running", "ExitCode": c.exit, "StartedAt": now, "FinishedAt": now},
				"Config": map[string]any{"Labels": c.labels}, "HostConfig": map[string]any{}, "NetworkSettings": map[string]any{"Networks": map[string]any{}}})
		case parts[len(parts)-1] == "start":
			job := c.labels["dill.job-name"]
			f.started = append(f.started, job)
			c.status, c.exit = "exited", f.exits[job]
			switch {
			case c.exit == stays:
				c.status, c.exit = "running", 0
			case c.exit < 0:
				c.status, c.exit = "dead", 0
			}
			w.WriteHeader(204)
		case parts[len(parts)-1] == "wait":
			if c.status == "dead" {
				answer(500, map[string]string{"message": "lost"})
				return
			}
			answer(200, map[string]any{"StatusCode": c.exit})
		default:
			missing()
		}
	case parts[0] == "images" && parts[len(parts)-1] == "json":
		answer(200, map[string]any{"Id": "sha256:" + strings.Repeat("1", 64), "RepoTags": []string{"job:1"}, "Config": map[string]any{}})
	case path == "/networks/create" || path == "/volumes/create":
		var body struct {
			Name   string
			Labels map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if parts[0] == "networks" {
			f.networks[body.Name] = body.Labels
			answer(201, map[string]any{"Id": body.Name})
		} else {
			f.volumes[body.Name] = body.Labels
			answer(201, map[string]any{"Name": body.Name, "Labels": body.Labels})
		}
	case parts[0] == "networks":
		if len(parts) == 2 {
			if labels, ok := f.networks[parts[1]]; ok {
				answer(200, map[string]any{"Id": parts[1], "Name": parts[1], "Labels": labels, "Driver": "bridge", "Scope": "local"})
				return
			}
			missing()
			return
		}
		list := []any{}
		for name, labels := range f.networks {
			list = append(list, map[string]any{"Id": name, "Name": name, "Labels": labels, "Driver": "bridge", "Scope": "local"})
		}
		answer(200, list)
	case parts[0] == "volumes":
		if len(parts) == 2 {
			if labels, ok := f.volumes[parts[1]]; ok {
				answer(200, map[string]any{"Name": parts[1], "Labels": labels, "Driver": "local"})
				return
			}
			missing()
			return
		}
		list := []any{}
		for name, labels := range f.volumes {
			list = append(list, map[string]any{"Name": name, "Labels": labels, "Driver": "local"})
		}
		answer(200, map[string]any{"Volumes": list})
	default:
		log404 := r.Method + " " + path
		answer(404, map[string]string{"message": "not faked: " + log404})
	}
}

type oneHost struct{ client agentapi.HostServiceClient }

func (d oneHost) Client(string) (agentapi.HostServiceClient, error) { return d.client, nil }

// jobRig is a real agent and Dill on the fake engine, reached as Brine reaches
// its own agent, or as it reaches a paired host.
func jobRig(t *testing.T, paired bool) (*jobEngine, *hostdeploy.Service, string) {
	t.Helper()
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	fake := newJobEngine()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	address := server.Listener.Addr().String()
	short, err := os.MkdirTemp("", "bj")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	socket := hosttest.UnixProxy(t, filepath.Join(short, "e.sock"), address)
	folders := map[string]string{}
	for _, name := range []string{"state", "secrets", "pkl", "snapshots"} {
		folders[name] = filepath.Join(short, name)
		testutil.OK(t, os.Mkdir(folders[name], 0o700))
	}
	opened, err := host.Open(t.Context(), host.Options{Engine: host.Docker, Socket: "unix://" + socket, StateDir: folders["state"], SecretsDir: folders["secrets"], PklPath: pkl})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	reader, err := engine.NewDockerEngineWithHost("tcp://" + address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	service := &agenthost.Service{Version: "test", Engine: reader, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}
	service.EnableDeploy(&agenthost.Deploying{Deployer: opened, Snapshots: folders["snapshots"]})

	var dir hostdeploy.Directory
	hostID := hostdeploy.LocalHost
	if !paired {
		access := func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
		service.Access = access
		local, err := agentlink.ServeLocal(service, access, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(local.Close)
		dir = oneHost{local.Client()}
	} else {
		manager, err := hosts.Open(t.TempDir(), hosts.Options{Image: "image", Logf: t.Logf})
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
		service.Access = link.Access
		ctx, stop := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { defer close(ended); _ = link.Run(ctx, service) }()
		t.Cleanup(func() { stop(); <-ended })
		connected := time.After(20 * time.Second)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for hostID = ""; hostID == ""; {
			select {
			case <-connected:
				t.Fatal("the host did not connect")
			case <-tick.C:
				if l := manager.List(); len(l) == 1 && l[0].Connected {
					hostID = l[0].ID
				}
			}
		}
		dir = manager
	}
	svc := hostdeploy.Bare(t, dir, hostdeploy.NewStore(t.TempDir()), nil)
	return fake, svc, hostID
}

// A job on a paired host that has the stack's containers, which Brine never
// deployed there, needs the confirmation a first deploy over them needs. This
// machine's stacks are Brine's own.
func TestJobOverAStackBrineNeverDeployedNeedsTakeOver(t *testing.T) {
	t.Parallel()
	for name, paired := range map[string]bool{"local": false, "paired": true} {
		t.Run(name, func(t *testing.T) {
			fake, svc, hostID := jobRig(t, paired)
			fake.containers["jobs_web"] = &jobContainer{id: strings.Repeat("a", 64), name: "jobs_web", status: "running",
				labels: map[string]string{"dill.managed": "true", "dill.stack": "jobs", "dill.service": "web"}}
			rec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Entrypoint: "main.pkl", Variables: map[string]string{},
				Source: jobSource(t), Action: hostdeploy.ActionJob, Job: "migrate"})
			if err != nil {
				t.Fatal(err)
			}
			if rec.TakeOver != paired {
				t.Fatalf("take-over: %v", rec.TakeOver)
			}
			if !paired {
				return
			}
			_, err = svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: "jobs", RequestID: rec.RequestID, Host: hostID, Actor: "owner", Variables: map[string]string{}})
			if !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || len(fake.runs()) != 0 {
				t.Fatalf("unconfirmed: %v %v", err, fake.runs())
			}
		})
	}
}

const jobRecipe = `amends "dill.pkl"
engine = "docker"
services {
  ["web"] { image = "job:1"; restart = "no" }
}
jobs {
  ["prepare"] { image = "job:1"; command { "true" } }
  ["migrate"] { image = "job:1"; command { "true" }; afterJobs { "prepare" } }
  ["seed"] { image = "job:1"; command { "true" }; trigger = "manual" }
}
`

func jobSource(t *testing.T) hostdeploy.Source {
	t.Helper()
	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"dill.pkl": string(schema), "main.pkl": jobRecipe}
	return hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
		return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
	}}
}

func TestJobLocal(t *testing.T) {
	t.Parallel()
	testJob(t, false)
}
func TestJobPaired(t *testing.T) {
	t.Parallel()
	testJob(t, true)
}

// The whole flow with Dill's own plan, apply and words, on Brine's own agent and
// on a paired host.
func testJob(t *testing.T, paired bool) {
	fake, svc, hostID := jobRig(t, paired)
	input := func(job string, retry bool) hostdeploy.PlanInput {
		return hostdeploy.PlanInput{Stack: "jobs", Host: hostID, Actor: "owner", Entrypoint: "main.pkl", Variables: map[string]string{},
			Source: jobSource(t), Action: hostdeploy.ActionJob, Job: job, RetryJob: retry}
	}
	plan := func(job string, retry bool) (*hostdeploy.Record, error) {
		return svc.Plan(t.Context(), input(job, retry))
	}
	run := func(rec *hostdeploy.Record) *hostdeploy.Record {
		t.Helper()
		r, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: "jobs", RequestID: rec.RequestID, Host: hostID, Actor: "owner", Variables: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for from := 0; ; {
			p := r.Wait(ctx, from)
			if p.Done {
				break
			}
			if ctx.Err() != nil {
				t.Fatal("the run did not finish")
			}
			from = p.Next
		}
		got, err := svc.Store.Load("jobs", rec.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	states := func(rec *hostdeploy.Record) string {
		var out []string
		for _, r := range hostdeploy.ResultOf(rec).GetResources() {
			out = append(out, r.GetResource().GetKind()+" "+r.GetResource().GetName()+"="+r.GetState())
		}
		return strings.Join(out, ", ")
	}

	// Success, with the job Dill runs first.
	rec, err := plan("migrate", false)
	if err != nil {
		if refused, ok := errors.AsType[*hostdeploy.Refused](err); ok {
			t.Fatalf("plan: %v: %s %v", err, refused.Refusal.GetDetail(), refused.Refusal.GetDiagnostics())
		}
		t.Fatal(err)
	}
	planned, err := hostdeploy.PlanOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range planned.GetChanges() {
		steps = append(steps, c.GetVerb()+" "+c.GetResource().GetName())
	}
	if strings.Join(steps, ",") != "run prepare,run migrate" || rec.TakeOver || len(fake.runs()) != 0 {
		t.Fatalf("plan: %v %+v %v", steps, rec, fake.runs())
	}
	got := run(rec)
	if got.Outcome != hostdeploy.OutcomeSucceeded || states(got) != "job prepare=done, job migrate=done" {
		t.Fatalf("success: %s %s %s", got.Outcome, got.Reason, states(got))
	}
	if deployed, err := svc.Store.Deployed("jobs", hostID, time.Time{}); err != nil || deployed {
		t.Fatalf("a job is not a deploy: %v %v", deployed, err)
	}

	// Failure: Dill's word, per job.
	fake.set("migrate", 3)
	if rec, err = plan("migrate", false); err != nil {
		t.Fatal(err)
	}
	got = run(rec)
	if got.Outcome != hostdeploy.OutcomeFailed || got.Reason != "job_failed" || states(got) != "job prepare=done, job migrate=failed" || got.Unresolved() {
		t.Fatalf("failure: %s %s %s", got.Outcome, got.Reason, states(got))
	}

	// An unknown job sends nothing.
	before := len(fake.runs())
	var refused *hostdeploy.Refused
	if _, err := plan("nothing", false); !errors.As(err, &refused) || refused.Refusal.GetDetail() != "unknown job" || hostdeploy.NeedsRetry(err, "nothing") {
		t.Fatalf("unknown job: %v", err)
	}

	// An exit that is never known stays unknown and blocks the stack.
	fake.set("seed", -1)
	if rec, err = plan("seed", false); err != nil {
		t.Fatal(err)
	}
	got = run(rec)
	if got.Outcome != hostdeploy.OutcomeUnknown || !got.Unresolved() || states(got) != "job seed=unknown" {
		t.Fatalf("unknown: %s %s %s", got.Outcome, got.Reason, states(got))
	}
	var blocked *hostdeploy.BlockedError
	if _, err := plan("seed", true); !errors.As(err, &blocked) {
		t.Fatalf("an unresolved request blocks the stack: %v", err)
	}
	if _, err := svc.Acknowledge(t.Context(), "jobs", rec.RequestID); err != nil {
		t.Fatal(err)
	}

	// Dill refuses it again without the explicit retry, which is then offered.
	_, err = plan("seed", false)
	if !hostdeploy.NeedsRetry(err, "seed") || hostdeploy.NeedsRetry(err, "migrate") {
		t.Fatalf("retry refusal: %v", err)
	}
	if len(fake.runs()) != before+1 {
		t.Fatalf("something was run again: %v", fake.runs())
	}
	fake.set("seed", 0)
	if rec, err = plan("seed", true); err != nil {
		t.Fatal(err)
	}
	if name, retry := rec.Job(); name != "seed" || !retry {
		t.Fatalf("record: %s %v", name, retry)
	}
	got = run(rec)
	if got.Outcome != hostdeploy.OutcomeSucceeded || states(got) != "job seed=done" {
		t.Fatalf("retry: %s %s %s", got.Outcome, got.Reason, states(got))
	}
	all, err := svc.Store.List("jobs")
	if err != nil || len(all) != 4 {
		t.Fatalf("history: %d %v", len(all), err)
	}
}

// A job name or a retry means nothing on another action, and the job action
// needs a name: nothing is asked of the host.
func TestJobFieldsAreRefusedElsewhere(t *testing.T) {
	t.Parallel()
	svc := hostdeploy.Bare(t, oneHost{}, hostdeploy.NewStore(t.TempDir()), nil)
	for _, in := range []hostdeploy.PlanInput{
		{Stack: "web", Action: hostdeploy.ActionJob},
		{Stack: "web", Action: hostdeploy.ActionUp, Job: "seed"},
		{Stack: "web", Action: hostdeploy.ActionStop, RetryJob: true},
		{Stack: "web", Action: hostdeploy.ActionJob, Job: strings.Repeat("j", hostdeploy.MaxJobName+1)},
	} {
		if _, err := svc.Plan(t.Context(), in); !errors.Is(err, hostdeploy.ErrJobName) {
			t.Errorf("%+v: %v", in, err)
		}
	}
}
