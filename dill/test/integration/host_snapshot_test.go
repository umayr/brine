//go:build integration

package integration

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const (
	snapshotOtherImage = "docker.io/library/busybox:1.35"
	snapshotVolumes    = `volumes { ["data"] {}; ["backups"] {} }`
	// copyData saves the file the service holds into the backups volume.
	copyData = `save { "sh"; "-c"; "cp /data/f /backups/$DILL_SNAPSHOT_ID" }; mounts { ["/data"] { volume = "data" }; ["/backups"] { volume = "backups" } }`
)

// snapshotDB is a service serving /data, with a snapshot block run by snapshot.
func snapshotDB(image, snapshot string) string {
	if !strings.Contains(snapshot, "keep {") {
		snapshot = "keep { count = 1 }; " + snapshot
	}
	return fmt.Sprintf(`image = %q; command { "sh"; "-c"; "trap 'exit 0' TERM; httpd -f -p 8080 -h /data & wait" }
environment { ["K"] = read("env:VALUE") }
mounts { ["/data"] { volume = "data" } }
snapshot { image = %q; %s }`, image, applyImage, snapshot)
}

type snapshotFixture struct {
	*applyFixture
	custom string // the service's containerName, when it has one
}

// name is the engine name of the service's container.
func (f snapshotFixture) name() string { return cmp.Or(f.custom, f.stack+"_db") }

func (f snapshotFixture) use(image, snapshot string) host.Request {
	body := snapshotDB(image, snapshot)
	if f.custom != "" {
		body = fmt.Sprintf("containerName = %q\n", f.custom) + body
	}
	f.recipeWith(snapshotVolumes, map[string]string{"db": body})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = time.Minute
	return r
}

func (f snapshotFixture) container() (id string, running bool) {
	f.t.Helper()
	id, state, _ := strings.Cut(runEngine(f.t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.name()), " ")
	return id, state == "true"
}

func (f snapshotFixture) saved(id string) string {
	f.t.Helper()
	return runEngine(f.t, f.env, "run", "--rm", "-v", f.stack+"_backups:/backups", applyImage, "cat", "/backups/"+id)
}

func (f snapshotFixture) records() []host.SnapshotRecord {
	f.t.Helper()
	records, err := f.h.Snapshots(f.ctx, f.stack)
	if err != nil {
		f.t.Fatal(err, failureDetail(err))
	}
	return records
}

func (f snapshotFixture) removeVolumes() {
	// Registered after the fixture's clean-up, so it runs before it.
	f.t.Cleanup(func() {
		_, _ = runEngineRaw(f.t, f.env, "rm", "-f", f.name())
		_, _ = runEngineRaw(f.t, f.env, "volume", "rm", "-f", f.stack+"_data", f.stack+"_backups")
		for _, ref := range f.snapshotTags() {
			_, _ = runEngineRaw(f.t, f.env, "rmi", ref)
		}
	})
}

// An update saves before it changes the image; a save that fails or times out
// leaves the old service running.
// proven checks what a result says of the save or the restore it has.
func proven(t *testing.T, res host.Result, verb host.Verb, stopped, restarted bool) {
	t.Helper()
	i := slices.IndexFunc(res.Resources, func(r host.ResourceResult) bool {
		return r.Resource.Kind == host.Snapshot && r.Verb == verb
	})
	if i < 0 || res.Resources[i].Stopped != stopped || res.Resources[i].Restarted != restarted {
		t.Fatalf("%s: want stopped %v, restarted %v: %+v", verb, stopped, restarted, res.Resources)
	}
}

func TestHostApplySnapshot(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	succeed := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
		return res
	}
	item := func(res host.Result) *host.ResourceResult {
		for i := range res.Resources {
			if res.Resources[i].Resource.Kind == host.Snapshot && res.Resources[i].Verb == host.VerbSave {
				return &res.Resources[i]
			}
		}
		return nil
	}
	write := func(value string) {
		t.Helper()
		runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo "+value+" > /data/f")
	}

	res := succeed(f.use(applyImage, copyData))
	var steps []host.ResourceResult
	for _, r := range res.Resources {
		if r.Resource.Kind == host.Snapshot {
			steps = append(steps, r)
		}
	}
	if len(steps) != 1 || steps[0].State != host.ResourceNotNeeded || len(f.records()) != 0 {
		t.Fatal("a first deployment saved:", res.Resources)
	}
	write("before")

	r := f.use(snapshotOtherImage, copyData)
	if p := f.plan(r); len(p.Snapshots) != 1 || p.Snapshots[0].Service != "db" || p.Snapshots[0].Action != host.SnapshotSave {
		t.Fatal("the plan:", p.Snapshots)
	}
	res = succeed(r)
	records := f.records()
	if len(records) != 1 || records[0].State != host.SnapshotSaved || records[0].ImageID == "" {
		t.Fatal(records)
	}
	first := records[0].ID
	if step := item(res); step == nil || step.State != host.ResourceDone || step.Resource.Name != first {
		t.Fatal(res.Resources)
	}
	proven(t, res, host.VerbSave, true, false)
	if got := f.saved(first); got != "before" {
		t.Fatal("saved", got)
	}

	// Replaced on the image it has, nothing is saved, and both say so.
	again := f.use(snapshotOtherImage, copyData)
	again.ForceRecreate = true
	if p := f.plan(again); len(p.Snapshots) != 1 || p.Snapshots[0].Action != host.SnapshotNotNeeded {
		t.Fatal("the plan:", p.Snapshots)
	}
	if step := item(succeed(again)); step == nil || step.State != host.ResourceNotNeeded || len(f.records()) != 1 {
		t.Fatal(step, f.records())
	}

	// A command that fails, then one that runs too long, the second with
	// rollback, which has to start again what the save stopped.
	for i, snapshot := range []string{
		`save { "sh"; "-c"; "exit 3" }`,
		`save { "sleep"; "300" }; timeout = 3.s`,
	} {
		write("kept")
		before, _ := f.container()
		r := f.use(applyImage, snapshot)
		r.Rollback = i == 1
		res, err := f.apply(r, f.plan(r))
		if err == nil || res.Outcome != host.OutcomeFailed || res.Reason != host.ReasonSnapshotFailed {
			t.Fatal(snapshot, err, failureDetail(err), res)
		}
		if after, running := f.container(); after != before || !running {
			t.Fatal(snapshot, "the old service:", before, after, running)
		}
		if newest := f.records()[0]; newest.State != host.SnapshotFailed {
			t.Fatal(snapshot, newest)
		}
		proven(t, res, host.VerbSave, true, true)
		got, err := f.h.Status(f.ctx, res.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		proven(t, got, host.VerbSave, true, true)
	}

	// Skipped, it is replaced with nothing saved.
	r = f.use(applyImage, `save { "sh"; "-c"; "exit 3" }`)
	r.SkipSnapshots = []string{"db"}
	before := len(f.records())
	if step := item(succeed(r)); step == nil || step.State != host.ResourceSkipped || len(f.records()) != before {
		t.Fatal(step, f.records())
	}

	// While running, over the stack network, as a database dump is taken. The
	// second one saved expires the first.
	write("served")
	r = f.use(snapshotOtherImage, `saveWhile = "running"; save { "sh"; "-c"; "wget -qO /backups/$DILL_SNAPSHOT_ID http://db:8080/f" }; mounts { ["/backups"] { volume = "backups" } }`)
	succeed(r)
	records = f.records()
	if records[0].State != host.SnapshotSaved || f.saved(records[0].ID) != "served" {
		t.Fatal(records[0])
	}
	if !slices.ContainsFunc(records, func(s host.SnapshotRecord) bool { return s.ID == first && s.State == host.SnapshotExpired }) {
		t.Fatal("the first is not expired:", records)
	}
}

// killedSave is a stack whose update was killed while the snapshot command ran:
// the service is stopped, the command runs on and the request is unknown.
func killedSave(t *testing.T) (f snapshotFixture, id string) {
	proxiedFixture, proxy := proxied(t)
	f = snapshotFixture{applyFixture: proxiedFixture}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	f.use(applyImage, copyData)
	f.up(t)
	runEngine(t, f.env, "exec", f.stack+"_db", "sh", "-c", "echo before > /data/f")

	r := f.use(snapshotOtherImage, `save { "sleep"; "300" }`)
	p := f.plan(r)
	held := proxy.add(call(http.MethodPost, pathWait), false, 0)
	held.armed.Store(true)
	id = f.id()
	child := f.startChild(id, r, p)
	select {
	case <-held.hit:
	case <-time.After(2 * time.Minute):
		child.Process.Kill()
		t.Fatal("the save never started")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	held.armed.Store(false)
	close(held.release)

	got, err := f.h.Status(f.ctx, id)
	if err != nil || got.Outcome != host.OutcomeUnknown || got.Reason != host.ReasonInterrupted {
		t.Fatal(got, err)
	}
	proven(t, got, host.VerbSave, false, false)
	if records := f.records(); len(records) != 1 || records[0].State != host.SnapshotUnknown {
		t.Fatal(records)
	}
	if _, running := f.container(); running {
		t.Fatal("the service was not stopped for the save")
	}
	return f, id
}

func (f snapshotFixture) helpers() string {
	f.t.Helper()
	return runEngine(f.t, f.env, "ps", "-a", "--filter", "label=dill.job-stack="+f.stack, "--format", "{{.Names}}")
}

// withoutBlock is the service on image with its snapshot block taken out.
func (f snapshotFixture) withoutBlock(image string) host.Request {
	body, _, _ := strings.Cut(snapshotDB(image, ""), "\nsnapshot {")
	f.recipeWith(snapshotVolumes, map[string]string{"db": body})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = time.Minute
	return r
}

func (f snapshotFixture) cliStartRefuses(name string) {
	f.t.Helper()
	start := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "start")
	start.Env = append(os.Environ(), "VALUE=x")
	if out, err := start.CombinedOutput(); err == nil || !strings.Contains(string(out), name) {
		f.t.Fatal("dill start beside a snapshot command:", err, string(out))
	}
	if _, running := f.container(); running {
		f.t.Fatal("started beside a snapshot command")
	}
}

func (f snapshotFixture) hostStartRefuses() {
	f.t.Helper()
	for _, action := range []host.Action{host.Start, host.Restart} {
		_, err := f.h.Plan(f.ctx, f.removal(action, true))
		if reasonOf(f.t, err) != host.ReasonSnapshotFailed || !strings.Contains(failureDetail(err), "dill-snapshot-") {
			f.t.Fatal(action, err, failureDetail(err))
		}
	}
}

// startsAfterAck is what an acknowledged leftover container allows: the dill
// command still refuses, and a host start stops it and starts the service.
func (f snapshotFixture) startsAfterAck(id string) {
	f.t.Helper()
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		f.t.Fatal(err)
	}
	f.cliStartRefuses("dill-snapshot-")
	r := f.removal(host.Start, true)
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		f.t.Fatal(err, failureDetail(err), res)
	}
	if _, running := f.container(); !running || f.helpers() != "" {
		f.t.Fatal("running:", running, "containers left:", f.helpers())
	}
}

// A process killed during a save leaves the request and the record unknown, and
// nothing starts the service beside the command it left until the request is
// acknowledged.
func TestHostApplySnapshotKilled(t *testing.T) {
	f, id := killedSave(t)
	f.hostStartRefuses()
	f.cliStartRefuses("dill-snapshot-")
	f.startsAfterAck(id)
}

// An acknowledged update stops the command that was left before saving again.
func TestHostApplySnapshotKilledSavesAgain(t *testing.T) {
	f, id := killedSave(t)
	if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	r := f.use(snapshotOtherImage, copyData)
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	records := f.records()
	if records[0].State != host.SnapshotSaved || f.saved(records[0].ID) != "before" {
		t.Fatal(records)
	}
	if left := f.helpers(); left != "" {
		t.Fatal("containers left:", left)
	}
}

// Taking the block out of the recipe does not free the service of the command
// its save left.
func TestHostApplySnapshotBlockRemoved(t *testing.T) {
	for _, settle := range []string{"start", "up"} {
		t.Run(settle, func(t *testing.T) {
			f, id := killedSave(t)
			r := f.withoutBlock(applyImage)
			f.hostStartRefuses()
			f.cliStartRefuses("dill-snapshot-")
			p := f.plan(r)
			if !slices.ContainsFunc(p.Checks, func(c host.Check) bool { return c.ID == host.CheckSnapshot && c.Status == host.CheckFail }) {
				t.Fatal(p.Checks)
			}
			if settle == "start" {
				f.startsAfterAck(id)
				return
			}
			if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal(err, failureDetail(err), res)
			}
			if _, running := f.container(); !running || f.helpers() != "" {
				t.Fatal("running:", running, "containers left:", f.helpers())
			}
		})
	}
}

// A snapshot command gets a secret as a variable, as a service and a job do.
func TestHostApplySnapshotSecretVariable(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.SecretsDir = filepath.Join(dir, "secrets") })}
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	grant := host.SecretGrant{Name: "token", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	if f.env == "podman" && runEngine(t, f.env, "info", "--format", "{{.Host.Security.Rootless}}") == "true" {
		t.Skip("rootless engines have no secret files")
	}
	if err := f.h.WriteSecret(f.ctx, f.stack, grant, []byte("token-value\n")); err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`save { "sh"; "-c"; "printf %%s \"$TOKEN\" > /backups/$DILL_SNAPSHOT_ID" }; mounts { ["/backups"] { volume = "backups" } }
secrets { ["token"] { uid = %d; gid = %d; variable = "TOKEN" } }`, grant.UID, grant.GID)
	succeed := func(image string) {
		t.Helper()
		body := snapshotDB(image, snapshot)
		f.recipeWith(fmt.Sprintf("name = %q; secrets { \"token\" }; %s", f.stack, snapshotVolumes), map[string]string{"db": body})
		r := f.request()
		r.Recipe.Variables, r.Timeout = map[string]string{"VALUE": "x"}, time.Minute
		if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
	}
	succeed(applyImage)
	succeed(snapshotOtherImage)
	records := f.records()
	if len(records) != 1 || f.saved(records[0].ID) != "token-value" {
		t.Fatalf("the save did not get the value: %+v", records)
	}
}

// A save and a restore reach, by name, what is on the service's own network.
func TestHostApplySnapshotNetworks(t *testing.T) {
	env := integrationEnv(t)
	if !joinsTwoNetworks(t, env.engine) {
		t.Skip("a container joins one network only")
	}
	var stack string
	// Before the fixture, so that it goes after the stack is down.
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "network", "rm", stack+"_back") })
	f := snapshotFixture{applyFixture: newApplyFixture(t)}
	stack = f.stack
	f.removeVolumes()
	runEngine(t, f.env, "pull", snapshotOtherImage)
	// The save asks the server itself; the restore runs without it, and asks
	// another on the same network.
	const commands = `saveWhile = "running"; save { "sh"; "-c"; "wget -q -O /backups/$DILL_SNAPSHOT_ID http://db:8080/f" }
restore { "sh"; "-c"; "wget -q -O /dev/null http://store:8080/ok && cp /backups/$DILL_SNAPSHOT_ID /data/f" }
mounts { ["/data"] { volume = "data" }; ["/backups"] { volume = "backups" } }`
	const onBack = "networks { [\"back\"] {} }\n"
	store := fmt.Sprintf(`image = %q; command { "sh"; "-c"; "trap 'exit 0' TERM; echo > /tmp/ok; httpd -f -p 8080 -h /tmp & wait" }
`, applyImage) + onBack
	use := func(image string) host.Request {
		f.recipeWith(`networks { ["back"] { internal = true } }; `+snapshotVolumes,
			map[string]string{"db": onBack + snapshotDB(image, commands), "store": store})
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": "x"}
		r.Timeout = time.Minute
		return r
	}
	f.succeed(use(applyImage))
	f.write("old")
	f.succeed(use(snapshotOtherImage))
	records := f.records()
	if len(records) != 1 || records[0].State != host.SnapshotSaved || f.saved(records[0].ID) != "old" {
		t.Fatal(records)
	}
	f.write("new")
	r := use(applyImage)
	r.Restore = map[string]string{"db": records[0].ID}
	r.Images = map[string]string{"db": records[0].ImageID, "store": runEngine(t, f.env, "inspect", "--format", "{{.Image}}", f.stack+"_store")}
	f.succeed(r)
	if got := f.data(); got != "old" || f.helpers() != "" {
		t.Fatal("restored", got, f.helpers())
	}
}
