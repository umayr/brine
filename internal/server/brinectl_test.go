//go:build linux || darwin

package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/cli"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// endingHost has every run of a job ended so, once ends says how.
type endingHost struct {
	*hosttest.DeployHost
	ends atomic.Int32
}

func (h *endingHost) ListJobRuns(ctx context.Context, in *agentapi.ListJobRunsRequest, o ...grpc.CallOption) (*agentapi.ListJobRunsResponse, error) {
	out, err := h.DeployHost.ListJobRuns(ctx, in, o...)
	state := agentapi.JobRunState(h.ends.Load())
	if err != nil || state == 0 {
		return out, err
	}
	out = proto.Clone(out).(*agentapi.ListJobRunsResponse)
	for _, r := range out.GetRuns().GetItems() {
		r.State = state
	}
	return out, nil
}

// brinectlRig is a Brine with the stack "blog", deployed to a synthetic host,
// and tokens of every kind that brinectl is used with.
type brinectlRig struct {
	*proposeRig
	host      *endingHost
	url       string
	viewer    string
	reads     string // limited: read blog
	deploys   string // limited: deploy blog
	elsewhere string // limited: deploy shop only
}

func newBrinectlRig(t *testing.T) *brinectlRig {
	t.Helper()
	f := newClassFixture(t)
	testutil.OK(t, f.authn.EnableLimitedTokens(f.s.Config.DataDir))
	dir := t.TempDir()
	stacks, err := testutil.NewFSStore(dir)
	testutil.OK(t, err)
	for _, name := range []string{"blog", "shop"} {
		testutil.Create(t, stacks, name, "amends \"x\"\n")
	}
	rig := &brinectlRig{proposeRig: &proposeRig{classFixture: f, t: t, stacks: stacks}, host: &endingHost{DeployHost: &hosttest.DeployHost{}}}
	web := hosttest.PlannedImage("nginx:1", "web")
	// What the records keep of a deploy: the image that ran, a job and data.
	web.Id, web.Jobs, web.Snapshots = "sha256:run", []string{"backup"}, []string{"web"}
	rig.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:run"}}
	rig.host.Images = []*agentapi.PlannedImage{web}
	rig.host.EngineImages = []string{"sha256:run"}
	cfg := config.Default()
	cfg.DataDir, cfg.Version = dir, "test"
	runner := dill.New()
	runner.Engine, runner.Socket = "docker", filepath.Join(t.TempDir(), "not-an-engine.sock")
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(&leftEngine{}, runner), Stacks: stacks, Auth: f.authn, Hosts: &deploys.Hosts{Local: rig.host}})
	f.s.deploys.SetRunsEvery(0)
	server := httptest.NewServer(f.s.router)
	t.Cleanup(server.Close)
	rig.url = server.URL
	rig.asOwner(func(r *http.Request) {
		rig.viewer, err = f.authn.CreateToken(r, f.password, "v", auth.RoleViewer, time.Hour)
	})
	testutil.OK(t, err)
	rig.reads, rig.deploys, rig.elsewhere = rig.limited("r", auth.RightRead, "blog"), rig.limited("d", auth.RightDeploy, "blog"), rig.limited("e", auth.RightDeploy, "shop")
	return rig
}

// person is someone with a home of their own, logged in with token.
type person struct {
	t    *testing.T
	url  string
	home string
	// dir is where the commands are run, and typed what the person types.
	dir, typed string
	terminal   bool
}

func (rig *brinectlRig) login(token string) (*person, string) {
	rig.t.Helper()
	return loggedIn(rig.t, rig.url, token)
}

func loggedIn(t *testing.T, url, token string) (*person, string) {
	t.Helper()
	p := &person{t: t, url: url, home: t.TempDir(), dir: t.TempDir(), typed: url + "\n" + token + "\n"}
	out := p.run(0, "login")
	if strings.Contains(out, token) {
		t.Fatal("login printed the token")
	}
	p.typed = ""
	return p, out
}

// environ is what the person's git sees: their own settings and no others.
func (p *person) environ() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + p.home, "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1"}
}

func (p *person) run(want int, args ...string) string {
	t := p.t
	t.Helper()
	self, err := os.Executable() // see TestMain
	testutil.OK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out bytes.Buffer
	code := cli.Run(ctx, args, cli.Env{Getenv: func(string) string { return "" }, Home: p.home, Version: "test", Dir: p.dir, Self: self, Environ: p.environ(),
		In: strings.NewReader(p.typed), Terminal: p.terminal, Out: &out, Err: &out})
	t.Logf("$ brinectl %s\n%s[exit %d]", strings.Join(args, " "), &out, code)
	if code != want {
		t.Errorf("%v: %d, want %d: %s", args, code, want, &out)
	}
	return out.String()
}

func (rig *brinectlRig) has(out string, words ...string) {
	rig.t.Helper()
	for _, want := range words {
		if !strings.Contains(out, want) {
			rig.t.Errorf("no %q in: %s", want, out)
		}
	}
}

// records are those of blog, newest first.
func (rig *brinectlRig) records() []*hostdeploy.Record {
	rig.t.Helper()
	out, err := hostdeploy.NewStore(filepath.Join(rig.s.Config.DataDir, "host-deploys")).List("blog")
	testutil.OK(rig.t, err)
	return out
}

func TestBrinectlDailyWork(t *testing.T) {
	t.Parallel()
	rig := newBrinectlRig(t)
	owner, out := rig.login(rig.ownerToken)
	rig.has(out, "Logged in to "+rig.url, "acts as: owner.")
	viewer, out := rig.login(rig.viewer)
	rig.has(out, "acts as: viewer.")
	reads, out := rig.login(rig.reads)
	rig.has(out, "acts as: limited token, read on 1 stack.")
	deployer, out := rig.login(rig.deploys)
	rig.has(out, "acts as: limited token, deploy on 1 stack.")
	elsewhere, _ := rig.login(rig.elsewhere)

	owner.run(0, "jobs", "local/blog")
	owner.run(0, "history", "local/blog")
	owner.run(3, "goback", "local/blog", "--yes")
	// Two versions.
	rig.has(owner.run(0, "update", "local/blog"), "local/blog: update succeeded")
	rig.has(owner.run(0, "update", "local/blog"), "local/blog: update succeeded")
	sent := rig.records()
	if len(sent) != 2 {
		t.Fatal("deploys:", len(sent))
	}
	first, second := sent[1], sent[0]
	for _, r := range sent {
		rig.host.Snapshots = append(rig.host.Snapshots, &agentapi.Snapshot{SnapshotId: r.SnapshotID, Stack: "blog", Digest: r.ArchiveDigest})
	}
	rig.has(owner.run(0, "history", "local/blog"), "SENT", "Succeeded", first.RequestID[:8], second.RequestID[:8], "admin")

	// Who may not, sends nothing.
	applies := rig.host.Applies
	for _, p := range []*person{viewer, reads, elsewhere} {
		p.run(3, "goback", "local/blog", "--yes")
		p.run(3, "job", "run", "local/blog", "migrate")
		p.run(3, "backup", "local/blog")
		p.run(3, "stop", "local/blog")
		p.run(3, "update", "local/blog")
	}
	for _, args := range [][]string{{"history", "local/blog"}, {"jobs", "local/blog"}, {"snapshots", "local/blog"}, {"job", "log", "local/blog", "migrate"}, {"updates", "local/blog"}} {
		elsewhere.run(3, args...)
	}
	// Without a terminal it is refused before anything is read or sent, and no
	// answer but yes goes on.
	rig.has(owner.run(3, "goback", "local/blog"), "add --yes")
	owner.terminal, owner.typed = true, "n\n"
	rig.has(owner.run(3, "goback", "local/blog"), "go back to the deploy of", "Go back? [y/N]", "not confirmed")
	owner.terminal, owner.typed = false, ""
	if rig.host.Applies != applies {
		t.Fatal("sent", rig.host.Applies-applies)
	}

	owner.terminal, owner.typed = true, "y\n"
	rig.has(owner.run(0, "goback", "local/blog"), "(request "+first.RequestID[:8]+")", "local/blog: goback succeeded")
	owner.terminal, owner.typed = false, ""
	if back := rig.records()[0]; back.GoBack != first.RequestID {
		t.Error("went back to", back.GoBack)
	}
	rig.has(owner.run(0, "goback", "local/blog", "--yes", "--to", second.RequestID[:8]), "goback succeeded")

	// Jobs.
	rig.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "migrate", Manual: true}, {Name: "backup", Manual: true, Schedule: &agentapi.JobSchedule{At: "03:00"}}}}
	rig.has(owner.run(0, "jobs", "local/blog"), "migrate", "backup", "Never run")
	rig.has(deployer.run(0, "job", "run", "local/blog", "migrate"), "local/blog: job migrate sent, run ", "brinectl jobs local/blog")
	rig.host.ends.Store(int32(agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED))
	rig.has(owner.run(0, "job", "run", "local/blog", "migrate", "--wait"), "local/blog: job migrate succeeded")
	rig.host.ends.Store(int32(agentapi.JobRunState_JOB_RUN_STATE_FAILED))
	rig.has(owner.run(1, "job", "run", "local/blog", "migrate", "--wait"), "job migrate failed")
	rig.host.ends.Store(int32(agentapi.JobRunState_JOB_RUN_STATE_UNKNOWN))
	rig.has(owner.run(4, "job", "run", "local/blog", "migrate", "--wait", "--timeout=2s"), "unknown")
	rig.host.ends.Store(0)
	rig.host.Log = &agentapi.JobLog{Text: "migrating\n\x1b]0;title\x07done\n", State: agentapi.JobLogState_JOB_LOG_STATE_CUT}
	rig.has(viewer.run(0, "job", "log", "local/blog", "migrate"), "migrating\n", `\x1b]0;title\x07done`, "Only the end")

	// Backup, first by the chosen job, then by a save of the data.
	// The snapshot block needs no schedule, but nothing runs that could be saved.
	rig.has(owner.run(3, "backup", "local/blog"), "no service to save is running")
	testutil.OK(t, rig.s.deploys.ResumeJob(t.Context(), "blog", "backup"))
	testutil.OK(t, rig.stacks.SetBackupJob("blog", "backup"))
	rig.host.ends.Store(int32(agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED))
	rig.has(owner.run(0, "backup", "local/blog"), "local/blog: backup succeeded")
	rig.host.ends.Store(0)
	testutil.OK(t, rig.stacks.SetBackupJob("blog", ""))
	rig.host.Jobs.Saves = []*agentapi.DeployedSave{{Service: "web", Schedule: &agentapi.JobSchedule{At: "03:00"}}}
	testutil.OK(t, rig.s.deploys.ResumeSave(t.Context(), "blog", "web"))
	rig.host.Existing = []*agentapi.Container{{Id: "c", Name: "blog-web", Stack: "blog", Image: "nginx:1", State: "running", Status: "Up 1 hour", Labels: map[string]string{"dill.service": "web"}}}
	rig.host.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	rig.has(owner.run(0, "backup", "local/blog"), "local/blog: backup succeeded")
	rig.has(owner.run(0, "jobs", "local/blog"), "Data saves:", "web", "Succeeded")
	rig.host.Saved = []*agentapi.DataSnapshot{{Id: "snap-1", Service: "web", State: "saved", Kind: "save", ImageId: "sha256:run"}}
	rig.has(viewer.run(0, "snapshots", "local/blog"), "snap-1", "web", "saved")

	// Updates.
	req := httptest.NewRequest(http.MethodPost, "/api/stacks/local/blog/updates", nil)
	req.Header.Set("Authorization", "Bearer "+rig.ownerToken)
	if w := rig.send(req); w.Code != 200 {
		t.Fatal("check:", w.Code, w.Body)
	}
	rig.has(viewer.run(0, "updates"), "local/blog", "nginx:1", "newer image", "Not known: local/shop: not checked since the last deploy")
	out = reads.run(0, "updates")
	rig.has(out, "local/blog", "newer image")
	if strings.Contains(out, "shop") {
		t.Error("a limited token was told of another stack")
	}

	// The folder's stack is said by its origin, not its name.
	folder := filepath.Join(t.TempDir(), "shop")
	testutil.OK(t, os.MkdirAll(filepath.Join(folder, "sub"), 0o755))
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", folder}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	run("init", "-q")
	owner.dir = filepath.Join(folder, "sub")
	rig.has(owner.run(2, "history"), "name the stack as host/name")
	run("remote", "add", "origin", rig.url+"/git/local/blog.git")
	rig.has(owner.run(0, "history"), second.RequestID[:8])
	rig.has(owner.run(0, "open"), rig.url+"/stacks/local/blog")
	if out := owner.run(0, "updates"); strings.Contains(out, "shop") {
		t.Error("in the folder of blog, updates told of shop:", out)
	}
	rig.has(owner.run(0, "updates", "--all"), "local/shop")
	run("remote", "set-url", "origin", "https://elsewhere.invalid/git/local/blog.git")
	owner.run(2, "history")
	owner.dir = t.TempDir()

	// What needs attention, before and after a deploy fails.
	before := rig.host.Applies
	rig.has(viewer.run(0, "attention"), "Nothing needs attention.")
	rig.has(viewer.run(0, "attention", "--json"), `"findings": []`)
	rig.host.Outcome = "failed"
	owner.run(1, "update", "local/blog")
	rig.has(viewer.run(6, "attention"), "WHAT", "local/blog", "Update failed")
	rig.has(reads.run(6, "attention"), "local/blog", "Not all of Brine is shown to this token.")
	rig.has(viewer.run(0, "history", "local/blog"), "Failed")
	rig.has(owner.run(3, "goback", "local/blog", "--yes"), "--to")
	if rig.host.Applies != before+1 {
		t.Error("sent", rig.host.Applies-before)
	}

	rig.has(owner.run(0, "logout"), "Logged out")
	rig.has(owner.run(2, "attention"), "brinectl login")
}
