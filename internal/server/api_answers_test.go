package server

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

var updateAnswers = flag.Bool("update-answers", false, "rewrite testdata/api_answers.txt")

// answerHost is a DeployHost whose answer to Apply waits for gate, when set.
type answerHost struct {
	*hosttest.DeployHost
	// A plan is sent after the route answered, so this is read while it is set.
	gate atomic.Pointer[chan struct{}]
}

func (h *answerHost) Apply(ctx context.Context, in *agentapi.ApplyRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ApplyResponse], error) {
	stream, err := h.DeployHost.Apply(ctx, in, opts...)
	gate := h.gate.Load()
	if err != nil || gate == nil {
		return stream, err
	}
	return gatedApply{stream, *gate}, nil
}

type gatedApply struct {
	grpc.ServerStreamingClient[agentapi.ApplyResponse]
	gate chan struct{}
}

func (s gatedApply) Recv() (*agentapi.ApplyResponse, error) {
	<-s.gate
	return s.ServerStreamingClient.Recv()
}

// answerDir is this machine's agent and the paired host h1, both host.
type answerDir struct{ host *answerHost }

func (d answerDir) List() []hosts.Host {
	return []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}
}
func (d answerDir) Get(id string) (hosts.Host, bool) { return d.List()[0], id == "h1" }
func (d answerDir) Client(id string) (agentapi.HostServiceClient, error) {
	if id != "h1" {
		return nil, hosts.ErrNotFound
	}
	return d.host, nil
}

// answerRig is a server with the stack "paired" on h1 and "local" on this
// machine, and what its API has answered.
type answerRig struct {
	t    *testing.T
	s    *Server
	host *answerHost
	out  *strings.Builder
	ids  []string // request IDs in the order they were first seen
	auth *auth.Authenticator
}

func newAnswerRig(t *testing.T, out *strings.Builder) *answerRig {
	t.Helper()
	d := webhookDeps(t)
	host := &answerHost{DeployHost: &hosttest.DeployHost{}}
	for _, name := range []string{"paired", "local"} {
		_, err := d.Stacks.Create(name, "amends \"x\"\n")
		testutil.OK(t, err)
	}
	testutil.OK(t, d.Stacks.SetHost("paired", "h1"))
	container := engine.ContainerInfo{Name: "local-web", Image: "nginx:1", State: "running", Status: "Up", Stack: "local",
		Labels: map[string]string{"dill.managed": "true", "dill.stack": "local", "dill.service": "web"}}
	runner := dill.New()
	local, err := d.Stacks.Get("local")
	testutil.OK(t, err)
	runner.ResolveStack = func(path string) (store.StackID, string, error) {
		if path != local.PklPath {
			return "", "", dill.ErrStackUnresolved
		}
		return "local", "local", nil
	}
	d.Agent = agent.NewLocalAgent(hosttest.NewEngine("d1", container), runner)
	d.Hosts = &deploys.Hosts{Local: host, Paired: answerDir{host}}
	return &answerRig{t: t, s: newServer(t, d), host: host, out: out, auth: d.Auth}
}

var (
	requestIDs = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	shortIDs   = regexp.MustCompile(`Request [0-9a-f]{8} `)
	timestamps = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
)

func (rig *answerRig) send(method, path, body string) *httptest.ResponseRecorder {
	rig.t.Helper()
	r := fixtureRequest(method, path, body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer fixture-token")
	w := httptest.NewRecorder()
	rig.s.router.ServeHTTP(w, r)
	return w
}

// call sends "METHOD path body" and writes down the answer. $first and $last are
// the first and the latest request ID an answer named.
func (rig *answerRig) call(line string) {
	rig.t.Helper()
	sent := line
	if len(rig.ids) > 0 {
		sent = strings.NewReplacer("$first", rig.ids[0], "$last", rig.ids[len(rig.ids)-1]).Replace(line)
	}
	method, rest, _ := strings.Cut(sent, " ")
	path, body, _ := strings.Cut(rest, " ")
	// A plan that is sent is answered while it runs.
	followed := strings.HasSuffix(path, "/apply")
	gate := make(chan struct{})
	if followed {
		rig.host.gate.Store(&gate)
	}
	w := rig.send(method, path, body)
	for _, id := range requestIDs.FindAllString(w.Body.String(), -1) {
		if !slices.Contains(rig.ids, id) {
			rig.ids = append(rig.ids, id)
		}
	}
	answer := shortIDs.ReplaceAllString(timestamps.ReplaceAllString(w.Body.String(), "<time>"), "Request <short> ")
	answer = requestIDs.ReplaceAllStringFunc(answer, func(id string) string { return fmt.Sprintf("<id%d>", slices.Index(rig.ids, id)+1) })
	fmt.Fprintf(rig.out, "%s\n  %d %q %q\n  %q\n", line, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"), answer)
	if !followed {
		// An answer can be read a moment before its request is let go of, and the
		// next one would find the stack busy with it.
		testutil.Eventually(rig.t, "the answered requests to be let go of", func() bool {
			return !slices.ContainsFunc(rig.ids, func(id string) bool { return rig.s.deploys.Following("paired", id) })
		})
		return
	}
	close(gate)
	rig.host.gate.Store(nil)
	if w.Code != http.StatusAccepted {
		return
	}
	at := strings.TrimSuffix(path, "/apply") + "/requests/" + rig.ids[len(rig.ids)-1]
	for end := time.Now().Add(20 * time.Second); !strings.Contains(rig.send("GET", at, "").Body.String(), `"state":"ended"`); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			rig.t.Fatal("the request did not end")
		}
	}
}

// keepFiles has the host keep what the stack's latest deploy was sent with,
// which a go back and a restore need.
func (rig *answerRig) keepFiles(stack string) {
	rig.t.Helper()
	rec, err := hostdeploy.NewStore(filepath.Join(rig.s.Config.DataDir, "host-deploys")).Load(store.StackID(stack), rig.ids[0])
	testutil.OK(rig.t, err)
	rig.host.Snapshots = []*agentapi.Snapshot{{Stack: stack, SnapshotId: rec.SnapshotID, Digest: rec.ArchiveDigest}}
}

// actions is every deploying route of a stack, as a caller sends it.
func actions(stack string) []string {
	// The stack "paired" is on the host h1, and every other on this machine.
	on := "/api/stacks/local/" + stack
	if stack == "paired" {
		on = "/api/stacks/h1/" + stack
	}
	at := "POST " + on + "/"
	return []string{
		at + "up", at + `up {"rollback":true}`, at + `up {"remove_snapshots":true}`,
		at + "stop", at + "start", at + "restart", at + "down",
		at + `teardown {"confirm":"` + stack + `"}`,
		at + `job {"job":"seed"}`, at + `job {"job":"seed","retry_job":true}`,
		at + `recover {"choice":"previous"}`, at + `recover {"choice":"current"}`,
		"GET " + on + "/plan",
		"GET " + on + "/snapshots",
		at + `restore-data {"service":"db","snapshot":"s1","confirm":"` + stack + `","restore_unrecorded":true}`,
		at + `accept-data {"services":["db"],"confirm":"` + stack + `"}`,
		at + "plan", at + `apply {"request":"$last"}`,
		"GET " + on + "/requests",
		"GET " + on + "/requests/$last",
		"GET " + on + "/requests/absent",
		at + "update/pull", at + `update {"request":"$last"}`,
		at + `goback {"request":"$first"}`,
	}
}

// The answers of the API's deploy routes are a contract with its callers:
// status, headers and words, byte for byte. Run with -update-answers to change
// them on purpose.
func TestAPIAnswersOfStackActions(t *testing.T) {
	// images has a deploy record what each service ran.
	images := func(h *answerHost) {
		h.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
		h.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "created", ImageId: "sha256:here"}}
	}
	saved := []*agentapi.DataSnapshot{{Id: "s1", Service: "db", State: "saved", Kind: "save", ImageId: "sha256:gone"}}
	data := func(h *answerHost) {
		h.Saved, h.EngineImages = saved, []string{"sha256:here"}
	}
	removeLocal := `DELETE /api/stacks/local/local {"remove_containers":true,"confirm":"local"}`
	const keep, change, settled, again = "the host keeps the files", "a variable changes", "nothing is left to change", "a new server"
	restart := "POST /api/containers/" + hosttest.ContainerID("local-web") + "/restart"
	halt := "POST /api/containers/" + hosttest.ContainerID("local-web") + "/stop"
	// Volumes of the stack's name that Brine did not deploy.
	volumes := func(h *answerHost) {
		data(h)
		h.Volumes = []*agentapi.Volume{{Name: "paired_data", Stack: "paired"}}
	}
	takeOver := func(extra string) []string {
		at := "POST /api/stacks/h1/paired/"
		body := func(fields string) string { return "{" + strings.Trim(fields+","+extra, ",") + "}" }
		return []string{
			at + "up " + body(""), again, at + "up " + body(`"rollback":true`), again,
			at + "job " + body(`"job":"seed"`), again,
			at + "update/pull " + body(""), at + "update " + body(`"request":"$last"`),
			at + "goback " + body(`"request":"$first"`),
			again, at + "restore-data " + body(`"service":"db","snapshot":"s1","confirm":"paired","restore_unrecorded":true`),
			again, at + "accept-data " + body(`"services":["db"],"confirm":"paired"`),
		}
	}
	var out strings.Builder
	for _, sc := range []struct {
		name  string
		host  func(*answerHost)
		calls []string
	}{
		{"back to an earlier deploy and its data", func(h *answerHost) {
			data(h)
			h.EngineImages = []string{"sha256:gone", "sha256:here"}
			images(h)
		}, []string{"POST /api/stacks/h1/paired/up", keep, change, `POST /api/stacks/h1/paired/goback {"request":"$first"}`,
			`POST /api/stacks/h1/paired/restore-data {"service":"db","snapshot":"s1","confirm":"paired","restore_unrecorded":true}`}},
		{"data a restore left unknown", func(h *answerHost) {
			images(h)
			h.DataUnknown = []*agentapi.UnknownData{{Service: "db"}}
		}, []string{"POST /api/stacks/h1/paired/up", keep, `POST /api/stacks/h1/paired/accept-data {"services":["db"],"confirm":"paired"}`,
			`POST /api/stacks/h1/paired/accept-data {"services":["db"],"confirm":"paired","may_be_writing":true}`}},
		{"nothing to change", nil,
			[]string{"POST /api/stacks/h1/paired/up", settled, "POST /api/stacks/h1/paired/plan", "POST /api/stacks/h1/paired/update/pull", "GET /api/stacks/h1/paired/requests"}},
		{"succeeded", data, actions("paired")},
		{"succeeded on this machine", data, append(actions("local"), restart, halt, removeLocal)},
		{"read-only host", func(h *answerHost) { h.ReadOnly = true }, append(actions("paired"), restart, halt, removeLocal)},
		{"the host refuses to plan", func(h *answerHost) {
			h.Refusal = &agentapi.Refusal{Reason: "unsupported", Detail: "synthetic detail"}
		}, append(actions("paired"), restart, halt, removeLocal)},
		{"the host refuses to apply", func(h *answerHost) {
			h.ApplyRefusal = &agentapi.Refusal{Reason: "busy", Detail: "synthetic detail"}
		}, []string{"POST /api/stacks/h1/paired/up", "POST /api/stacks/h1/paired/plan", `POST /api/stacks/h1/paired/apply {"request":"$last"}`, restart, halt, removeLocal}},
		{"failed", func(h *answerHost) {
			h.Outcome, h.Reason, h.Detail = "failed", "execution_failed", "synthetic detail"
			h.Did = []*agentapi.DeployStep{hosttest.FailedStep("job", "job", "seed", 2)}
			h.Did[0].Start, h.Did[0].End = nil, nil
			h.Failed = []*agentapi.FailedOutput{{Resource: &agentapi.DeployResource{Kind: "job", Name: "seed"}, Lines: []string{"synthetic line"}}}
			h.Resources = []*agentapi.ResourceResult{
				{Resource: &agentapi.DeployResource{Kind: "job", Name: "seed"}, State: "failed"},
				{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "db", Service: "db"}, Verb: "save", State: "failed", Stopped: true},
				{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "s0", Service: "db"}, Verb: "remove", State: "failed"},
			}
		}, []string{"POST /api/stacks/h1/paired/up", `POST /api/stacks/h1/paired/job {"job":"seed"}`, "POST /api/stacks/h1/paired/plan",
			`POST /api/stacks/h1/paired/apply {"request":"$last"}`, "GET /api/stacks/h1/paired/requests/$last", restart, halt, removeLocal}},
		{"failed, with only the host's words", func(h *answerHost) {
			h.Outcome, h.Reason, h.Detail = "failed", "execution_failed", "synthetic detail"
		}, []string{"POST /api/stacks/h1/paired/up"}},
		{"a check failed", func(h *answerHost) {
			h.Outcome, h.Reason = "declined", "check_failed"
			h.ResultChecks = []*agentapi.PlanCheck{{Id: "ports", Status: "failed", Detail: "synthetic detail", Remedy: "synthetic remedy",
				Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}}}
		}, []string{"POST /api/stacks/h1/paired/up", `POST /api/stacks/h1/paired/job {"job":"seed"}`, removeLocal}},
		{"declined", func(h *answerHost) { h.Outcome, h.Reason, h.Detail = "declined", "stale", "synthetic\n  detail" },
			[]string{"POST /api/stacks/h1/paired/up", removeLocal}},
		{"no result", func(h *answerHost) { h.NoResult = true },
			[]string{"POST /api/stacks/h1/paired/up", "POST /api/stacks/h1/paired/stop", `POST /api/stacks/h1/paired/job {"job":"seed"}`,
				"POST /api/stacks/h1/paired/update/pull", "GET /api/stacks/h1/paired/requests", "DELETE /api/stacks/h1/paired", restart, halt, removeLocal}},
		{"a connection lost", func(h *answerHost) { h.ApplyErr = errors.New("synthetic") },
			[]string{"POST /api/stacks/h1/paired/up", "POST /api/stacks/h1/paired/stop", removeLocal}},
		{"no answer to a restart", func(h *answerHost) { h.NoResult = true }, []string{restart, restart}},
		{"volumes to take over, none named", volumes, takeOver("")},
		{"volumes to take over, named", volumes, takeOver(`"take_over_volumes":["paired_data"]`)},
		{"volumes to take over, others named", volumes, takeOver(`"take_over_volumes":["other"]`)},
		{"no volumes, some named", data, takeOver(`"take_over_volumes":["paired_data"]`)},
		{"a job of the stack has no known exit", func(h *answerHost) {
			h.Refusal = &agentapi.Refusal{Reason: "job_retry_required", Detail: "seed"}
		}, []string{`POST /api/stacks/h1/paired/job {"job":"seed"}`}},
		{"deleted", nil, []string{"DELETE /api/stacks/h1/paired", removeLocal}},
	} {
		fmt.Fprintf(&out, "== %s\n", sc.name)
		rig := newAnswerRig(t, &out)
		if sc.host != nil {
			sc.host(rig.host)
		}
		for _, line := range sc.calls {
			switch line {
			case again:
				rig = newAnswerRig(t, &out)
				sc.host(rig.host)
			case keep:
				rig.keepFiles("paired")
			case settled:
				rig.host.Verb = "none"
			case change:
				variables, err := configvars.New(rig.s.Config.DataDir, rig.s.Stacks)
				testutil.OK(t, err)
				testutil.OK(t, variables.Set("paired", "GREETING", "synthetic", false))
			default:
				rig.call(line)
			}
		}
	}
	const golden = "testdata/api_answers.txt"
	if *updateAnswers {
		testutil.OK(t, os.WriteFile(golden, []byte(out.String()), 0o644))
	}
	want, err := os.ReadFile(golden)
	testutil.OK(t, err)
	if got := []byte(out.String()); !bytes.Equal(got, want) {
		a, b := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
		for i := range min(len(a), len(b)) {
			if a[i] != b[i] {
				t.Fatalf("line %d:\n got %s\nwant %s", i+1, a[i], b[i])
			}
		}
		t.Fatalf("%d lines, want %d", len(a), len(b))
	}
}
