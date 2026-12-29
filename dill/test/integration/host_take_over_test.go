//go:build integration

package integration

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// oldApp is a two-service app as Compose would have made it: a database that
// writes into a named volume and a web server that publishes a port and serves
// what the volume holds.
type oldApp struct {
	f        *applyFixture
	db, web  string
	data     string
	hostPort int
	// worker is a service the recipe adds to the app.
	worker bool
	// conf is a folder the database mounts beside its volume, or "".
	conf string
	// jobs are the recipe's, as Pkl entries.
	jobs string
	// restart is the policy both containers have.
	restart string
}

// keepsRestart reports whether the engine cannot change a restart policy, as
// Podman before 5.1.
func keepsRestart(t *testing.T, env string) bool {
	t.Helper()
	if env != "podman" {
		return false
	}
	var major, minor int
	v := runEngine(t, env, "version", "--format", "{{.Server.Version}}")
	if _, err := fmt.Sscanf(v, "%d.%d", &major, &minor); err != nil {
		t.Fatalf("Podman's version %q: %v", v, err)
	}
	return major < 5 || major == 5 && minor < 1
}

// removeNow removes a container, if there is one, without waiting for it to
// stop. Only Podman takes a time for that.
func removeNow(env, name string) {
	args := []string{"rm", "-f", name}
	if env == "podman" {
		args = []string{"rm", "-f", "-t", "0", name}
	}
	_ = exec.Command(engineBinaryName(env), args...).Run()
}

// startOldApp runs the app; dbArgs are further options of the database's run.
func startOldApp(f *applyFixture, dbArgs ...string) *oldApp {
	f.t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	app := &oldApp{f: f, db: f.stack + "-db", web: f.stack + "-web", data: f.stack + "_old-data", hostPort: listener.Addr().(*net.TCPAddr).Port, restart: "unless-stopped"}
	if keepsRestart(f.t, f.env) {
		app.restart = "no"
	}
	listener.Close()
	f.t.Cleanup(func() {
		for _, name := range []string{app.db, app.web, app.db + ".dill-taken-over", app.web + ".dill-taken-over"} {
			removeNow(f.env, name)
		}
		_ = exec.Command(engineBinaryName(f.env), "volume", "rm", app.data).Run()
	})
	runEngine(f.t, f.env, "pull", applyImage)
	f.volume(f.t, app.data)
	labels := func(service string) []string {
		return []string{"--label", "com.docker.compose.project=" + f.stack, "--label", "com.docker.compose.service=" + service, "--restart", app.restart}
	}
	runEngine(f.t, f.env, slices.Concat([]string{"run", "-d", "--name", app.db}, labels("db"), dbArgs, []string{"-v", app.data + ":/data", applyImage,
		"sh", "-c", "[ -f /data/index.html ] || echo old-data > /data/index.html; trap 'exit 0' TERM; while true; do sleep 1; done"})...)
	runEngine(f.t, f.env, slices.Concat([]string{"run", "-d", "--name", app.web}, labels("web"), []string{"-v", app.data + ":/www", "-p", fmt.Sprintf("127.0.0.1:%d:80", app.hostPort), applyImage,
		"sh", "-c", webServer})...)
	app.serves("old-data")
	return app
}

// recipe writes the app's recipe; web is the web server's command.
func (a *oldApp) recipe(web string) {
	a.f.t.Helper()
	db := fmt.Sprintf(`containerName = %q; image = %q; pullPolicy = "never"; command { "sh"; "-c"; "trap 'exit 0' TERM; while true; do sleep 1; done" }; mounts { ["/data"] { volume = "data" } }`, a.db, applyImage)
	server := fmt.Sprintf(`containerName = %q; image = %q; pullPolicy = "never"; %s; mounts { ["/www"] { volume = "data" } }; ports { ["web"] { target = 80; published = %d; hostIp = "127.0.0.1" } }; dependsOn { ["db"] {} }`, a.web, applyImage, web, a.hostPort)
	if a.conf != "" {
		db = strings.Replace(db, `["/data"] { volume = "data" }`, fmt.Sprintf(`["/data"] { volume = "data" }; ["/conf"] { bind = %q }`, a.conf), 1)
	}
	services := map[string]string{"db": db, "web": server}
	if a.worker {
		services["worker"] = fmt.Sprintf(`containerName = %q; image = %q; pullPolicy = "never"; command { "sh"; "-c"; "trap 'exit 0' TERM; while true; do sleep 1; done" }; mounts { ["/data"] { volume = "data" } }; dependsOn { ["db"] {} }`, a.f.stack+"-worker", applyImage)
		services["web"] = strings.Replace(server, `["db"] {}`, `["db"] {}; ["worker"] {}`, 1)
		a.f.t.Cleanup(func() { removeNow(a.f.env, a.f.stack+"-worker") })
	}
	a.f.recipeWith(fmt.Sprintf(`volumes { ["data"] { ownership = "external"; engineName = %q } }; jobs { %s };`, a.data, a.jobs), services)
}

// webServer serves the volume and ends when told to, so that the tests do not
// sit out stop timeouts.
const webServer = `trap 'exit 0' TERM; httpd -f -p 80 -h /www & wait`

var serve = `command { "sh"; "-c"; "` + webServer + `" }`

// serves waits until the published port answers with what is wanted.
func (a *oldApp) serves(want string) {
	a.f.t.Helper()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	var last string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		response, err := client.Get("http://127.0.0.1:" + strconv.Itoa(a.hostPort) + "/")
		if err != nil {
			last = err.Error()
			continue
		}
		buffer := make([]byte, 64)
		n, _ := response.Body.Read(buffer)
		response.Body.Close()
		if last = strings.TrimSpace(string(buffer[:n])); last == want {
			return
		}
	}
	a.f.t.Fatalf("the published port answers %q, want %q", last, want)
}

// container reads an old or new container's state by name.
func (a *oldApp) container(name string) (id, state, restart string) {
	a.f.t.Helper()
	out := runEngine(a.f.t, a.f.env, "inspect", "--format", "{{.Id}} {{.State.Status}} {{.HostConfig.RestartPolicy.Name}}", name)
	fields := strings.Fields(out)
	if len(fields) == 2 {
		fields = append(fields, "no")
	}
	return fields[0], fields[1], fields[2]
}

// restored checks that the old app is as it was before the take-over.
func (a *oldApp) restored(ids [2]string) {
	a.f.t.Helper()
	for i, name := range []string{a.db, a.web} {
		id, state, restart := a.container(name)
		if id != ids[i] || state != "running" || restart != a.restart {
			a.f.t.Fatalf("%s: id %s state %s restart %s", name, id, state, restart)
		}
	}
	if out, err := runEngineRaw(a.f.t, a.f.env, "inspect", a.f.stack+"-worker"); err == nil {
		a.f.t.Fatal("the added service's container is left beside the old app:", out)
	}
	a.serves("old-data")
}

// request is an apply of the recipe that takes the old containers over, with
// the plan that reviewed it.
func (a *oldApp) request() (host.Request, host.Plan, [2]string) {
	a.f.t.Helper()
	r := a.f.request()
	// A web server that is a container's first process takes its whole stop
	// timeout, and the new containers then have to stay up.
	r.Timeout = time.Minute
	_, err := a.f.h.Plan(a.f.ctx, r)
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || len(failure.Held) != 2 {
		a.f.t.Fatalf("planning without take-over: %v %+v", err, failure)
	}
	var ids [2]string
	for _, held := range failure.Held {
		switch held.Name {
		case a.db:
			ids[0] = held.ID
		case a.web:
			ids[1] = held.ID
		default:
			a.f.t.Fatalf("held %+v", held)
		}
		if held.Refused != "" {
			a.f.t.Fatalf("refused %+v", held)
		}
	}
	r.TakeOver = ids[:]
	return r, a.f.plan(r), ids
}

func TestHostTakeOverMovesARunningApp(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	app.recipe(serve)
	r, p, ids := app.request()
	app.serves("old-data")
	taking := 0
	for _, change := range p.Changes {
		if change.Verb == host.VerbTakeOver {
			taking++
		}
	}
	if taking != 2 {
		t.Fatalf("plan changes %+v", p.Changes)
	}

	started := time.Now()
	result, err := f.apply(r, p)
	if err != nil || result.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), result.Outcome)
	}
	t.Logf("applied in %s", time.Since(started).Round(100*time.Millisecond))
	app.serves("old-data")
	for i, name := range []string{app.db, app.web} {
		if id, state, _ := app.container(name); id == ids[i] || state != "running" {
			t.Fatalf("%s is still %s %s", name, id, state)
		}
		id, state, restart := app.container(name + ".dill-taken-over")
		if id != ids[i] || state != "exited" || restart != "no" {
			t.Fatalf("old %s: %s %s %s", name, id, state, restart)
		}
	}

	// The kept containers are not asked about again, and the app is Dill's.
	again := f.plan(f.request())
	for _, change := range again.Changes {
		if change.Verb != host.VerbNone {
			t.Fatalf("plan after the take-over %+v", again.Changes)
		}
	}
	kept, err := f.h.KeptContainers(f.ctx, f.stack)
	if err != nil || len(kept) != 2 {
		t.Fatal(kept, err)
	}

	removed, err := f.h.RemoveKept(f.ctx, f.stack, []string{ids[0], ids[1]})
	if err != nil || len(removed) != 2 {
		t.Fatal(removed, err)
	}
	if kept, err := f.h.KeptContainers(f.ctx, f.stack); err != nil || len(kept) != 0 {
		t.Fatal(kept, err)
	}
	if !volumeExists(t, f.env, app.data) {
		t.Fatal("the volume went with the kept containers")
	}
	app.serves("old-data")
}

func TestHostTakeOverGoesBackWhenUnhealthy(t *testing.T) {
	for name, web := range map[string]string{
		"exits":     `command { "sh"; "-c"; "sleep 1; exit 3" }; restart = "no"`,
		"unhealthy": serve + `; healthcheck { test { "CMD"; "false" }; interval = 1.s; retries = 2 }`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			app := startOldApp(f)
			app.recipe(web)
			r, p, ids := app.request()
			result, err := f.apply(r, p)
			if reasonOf(t, err) != host.ReasonUnhealthy || result.Outcome != host.OutcomeFailed {
				t.Fatal(result.Outcome, err, failureDetail(err))
			}
			app.restored(ids)
			for _, name := range []string{app.db, app.web} {
				if out, err := runEngineRaw(t, f.env, "inspect", name+".dill-taken-over"); err == nil {
					t.Fatal("renamed container left", out)
				}
			}
			if kept, err := f.h.KeptContainers(f.ctx, f.stack); err != nil || len(kept) != 0 {
				t.Fatal(kept, err)
			}
			// Nothing is left to recover.
			app.request()
		})
	}
}

// neverBoth checks that old and new containers, which share the data, are not
// running at once.
func (a *oldApp) neverBoth(ids [2]string) {
	a.f.t.Helper()
	old, taken := 0, 0
	for line := range strings.Lines(runEngine(a.f.t, a.f.env, "ps", "--no-trunc", "--format", "{{.ID}} {{.Names}}")) {
		switch id, name, _ := strings.Cut(strings.TrimSpace(line), " "); {
		case slices.Contains(ids[:], id):
			old++
		case name == a.db || name == a.web || name == a.f.stack+"-worker":
			taken++
		}
	}
	if old > 0 && taken > 0 {
		a.f.t.Fatalf("%d old and %d new containers run at once", old, taken)
	}
}

// killDuring applies in a process of its own and kills it while the engine call
// that stop chooses is held, so that the call never happens. false means the
// apply finished without making such a call.
func (a *oldApp) killDuring(proxy *faultProxy, id string, r host.Request, p host.Plan, stop func(*http.Request) bool) bool {
	a.f.t.Helper()
	rule := proxy.add(stop, false, 1)
	rule.armed.Store(true)
	defer rule.armed.Store(false)
	child := a.f.startChild(id, r, p)
	finished := make(chan struct{})
	go func() { _ = child.Wait(); close(finished) }()
	select {
	case <-rule.hit:
	case <-finished:
		return false
	case <-time.After(2 * time.Minute):
		a.f.t.Fatal("the apply neither made the call nor finished")
	}
	if err := child.Process.Kill(); err != nil {
		a.f.t.Fatal(err)
	}
	<-finished
	return true
}

// recovers settles a killed request and, if the take-over had begun, puts back
// the state asked for.
func (a *oldApp) recovers(id string, r host.Request, to host.RecoverChoice) {
	a.f.t.Helper()
	f := a.f
	got, err := f.h.Status(f.ctx, id)
	if err != nil {
		a.f.t.Fatal(err)
	}
	if got.Outcome == host.OutcomeUnknown {
		if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
			a.f.t.Fatal(err)
		}
	}
	// Nothing had been renamed or stopped yet where the plan still goes ahead.
	if _, err := f.h.Plan(f.ctx, r); err == nil {
		return
	}
	recovery := host.Request{Action: host.Recover, Stack: f.stack, Recover: to, Timeout: time.Minute}
	result, err := f.apply(recovery, f.plan(recovery))
	if err != nil || result.Outcome != host.OutcomeSucceeded {
		a.f.t.Fatal(err, failureDetail(err), result.Outcome, result.Resources)
	}
}

// The apply is killed before each call to the engine that changes something,
// one after another until it gets through. Recovering brings the old app back,
// and nothing of the new one stays, also not of a service the recipe adds.
func TestHostTakeOverKilledAtEachStep(t *testing.T) {
	f, proxy := proxied(t)
	app := startOldApp(f)
	app.worker = true
	app.recipe(serve)
	for n := int32(1); ; n++ {
		if n > 60 {
			t.Fatal("too many calls")
		}
		r, p, ids := app.request()
		id := f.id()
		var seen atomic.Int32
		var at atomic.Value
		killed := app.killDuring(proxy, id, r, p, func(request *http.Request) bool {
			if request.Method == http.MethodGet || request.Method == http.MethodHead || seen.Add(1) != n {
				return false
			}
			at.Store(request.Method + " " + request.URL.Path)
			return true
		})
		if !killed {
			app.serves("old-data")
			t.Logf("killed at %d calls", n-1)
			return
		}
		t.Logf("killed before call %d: %s", n, at.Load())
		app.neverBoth(ids)
		app.recovers(id, r, host.RecoverPrevious)
		app.restored(ids)
	}
}

// Killed while waiting for the new containers, the take-over can be finished
// instead of undone.
func TestHostTakeOverKilledAndKept(t *testing.T) {
	f, proxy := proxied(t)
	app := startOldApp(f)
	app.recipe(serve)
	r, p, ids := app.request()
	id := f.id()
	var started atomic.Int32
	start := call(http.MethodPost, `/containers/[^/]+/start$`)
	if !app.killDuring(proxy, id, r, p, func(request *http.Request) bool {
		if start(request) {
			started.Add(1)
			return false
		}
		return started.Load() == 2 && request.Method == http.MethodGet && strings.Contains(request.URL.Path, "/containers/")
	}) {
		t.Fatal("the apply finished without waiting")
	}
	app.neverBoth(ids)
	app.recovers(id, r, host.RecoverCurrent)
	app.serves("old-data")
	for i, name := range []string{app.db, app.web} {
		if now, state, _ := app.container(name); now == ids[i] || state != "running" {
			t.Fatalf("%s is %s %s", name, now, state)
		}
	}
	if kept, err := f.h.KeptContainers(f.ctx, f.stack); err != nil || len(kept) != 2 {
		t.Fatal(kept, err)
	}
}

func TestHostTakeOverRefusesAContainerThatWouldVanish(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	runEngine(t, f.env, "rm", "-f", app.db)
	runEngine(t, f.env, "run", "-d", "--rm", "--name", app.db, applyImage, "sleep", "600")
	app.recipe(serve)
	r := f.request()
	_, err := f.h.Plan(f.ctx, r)
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || len(failure.Held) != 2 {
		t.Fatal(err)
	}
	for _, held := range failure.Held {
		r.TakeOver = append(r.TakeOver, held.ID)
	}
	_, err = f.h.Plan(f.ctx, r)
	failure, ok = errors.AsType[*host.Error](err)
	if !ok || len(failure.Checks) != 1 || failure.Checks[0].Resource.Name != app.db || !strings.Contains(failure.Checks[0].Detail, "--rm") {
		t.Fatalf("%v %+v", err, failure)
	}
	app.serves("old-data")
}

// refusedFor plans the take-over of all that is held and wants it refused for
// the container, with the reason.
func (a *oldApp) refusedFor(r host.Request, name, why string) {
	a.f.t.Helper()
	_, err := a.f.h.Plan(a.f.ctx, r)
	failure, ok := errors.AsType[*host.Error](err)
	if !ok {
		a.f.t.Fatalf("planning beside the old app: %v", err)
	}
	for _, held := range failure.Held {
		r.TakeOver = append(r.TakeOver, held.ID)
	}
	_, err = a.f.h.Plan(a.f.ctx, r)
	failure, ok = errors.AsType[*host.Error](err)
	if !ok || !slices.ContainsFunc(failure.Checks, func(c host.Check) bool {
		return c.Resource.Name == name && strings.Contains(c.Detail, why)
	}) {
		a.f.t.Fatalf("want %s refused for %q: %v %+v", name, why, err, failure)
	}
	a.serves("old-data")
}

func TestHostTakeOverRefusesAFixedRestartPolicy(t *testing.T) {
	f := newApplyFixture(t)
	if !keepsRestart(t, f.env) {
		t.Skip("this engine can change a restart policy")
	}
	app := startOldApp(f)
	app.recipe(serve)
	runEngine(t, f.env, "rm", "-f", "-t", "0", app.db)
	runEngine(t, f.env, "run", "-d", "--name", app.db, "--label", "com.docker.compose.project="+f.stack, "--label", "com.docker.compose.service=db",
		"--restart", "always", "-v", app.data+":/data", applyImage, "sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
	app.refusedFor(f.request(), app.db, "restart policy always")
}

func TestHostTakeOverRefusesAnotherWriter(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	backup := f.stack + "-backup"
	t.Cleanup(func() { removeNow(f.env, backup) })
	runEngine(t, f.env, "run", "-d", "--name", backup, "-v", app.data+":/elsewhere", applyImage, "sleep", "600")
	app.recipe(serve)
	app.refusedFor(f.request(), backup, "mounts at another path")
}

func TestHostTakeOverRefusesDataLeftBehind(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	old := app.data
	app.data = f.stack + "_fresh"
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "volume", "rm", app.data).Run() })
	f.volume(t, app.data)
	app.recipe(serve)
	app.data = old
	app.refusedFor(f.request(), app.db, "mount that volume at /data in service db")
}

func TestHostTakeOverHonoursTheStopTime(t *testing.T) {
	f, proxy := proxied(t)
	app := startOldApp(f, "--stop-timeout", "150")
	app.recipe(serve)

	// The minute a deployment has here is less than the database may take.
	short := f.request()
	short.Timeout = time.Minute
	app.refusedFor(short, app.db, "does not fit")

	var stops sync.Map
	rule := proxy.add(func(request *http.Request) bool {
		if strings.HasSuffix(request.URL.Path, "/stop") {
			stops.Store(cmp.Or(request.URL.Query().Get("t"), request.URL.Query().Get("timeout")), true)
		}
		return false
	}, false, 1)
	rule.armed.Store(true)
	r := f.request()
	r.Timeout = 5 * time.Minute
	_, err := f.h.Plan(f.ctx, r)
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || len(failure.Held) != 2 {
		t.Fatal(err)
	}
	for _, held := range failure.Held {
		r.TakeOver = append(r.TakeOver, held.ID)
	}
	if result, err := f.apply(r, f.plan(r)); err != nil || result.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), result.Outcome)
	}
	if _, ok := stops.Load("150"); !ok {
		t.Fatal("the database was not given its own stop time")
	}
}

// onSecondStart does something once the second new container is being started,
// which is after the old ones are set aside and the database is up.
func onSecondStart(proxy *faultProxy, do func()) {
	var starts atomic.Int32
	start := call(http.MethodPost, `/containers/[^/]+/start$`)
	rule := proxy.add(func(request *http.Request) bool {
		if start(request) && starts.Add(1) == 2 {
			do()
		}
		return false
	}, false, 1)
	rule.armed.Store(true)
}

// An old container that cannot start again keeps no other one down.
func TestHostTakeOverStartsEachOldContainerThatCan(t *testing.T) {
	f, proxy := proxied(t)
	conf := filepath.Join(t.TempDir(), "conf")
	if err := os.Mkdir(conf, 0o755); err != nil {
		t.Fatal(err)
	}
	app := startOldApp(f, "--mount", "type=bind,source="+conf+",target=/conf")
	app.conf = conf
	app.recipe(`command { "sh"; "-c"; "sleep 1; exit 3" }; restart = "no"`)
	r, p, ids := app.request()
	onSecondStart(proxy, func() { _ = os.Remove(conf) })
	result, err := f.apply(r, p)
	if err == nil || result.Outcome == host.OutcomeSucceeded {
		t.Fatal(err, result.Outcome)
	}
	if !strings.Contains(failureDetail(err), app.db) {
		t.Fatal("the container that did not start is not named:", failureDetail(err))
	}
	if id, state, _ := app.container(app.web); id != ids[1] || state != "running" {
		t.Fatal("web", id, state)
	}
	if id, state, _ := app.container(app.db); id != ids[0] || state == "running" {
		t.Fatal("db", id, state)
	}
	app.serves("old-data")
}

// An old container that someone removed blocks neither the recovery nor what
// comes after, also when all of them are gone.
func TestHostTakeOverRecoversWithoutARemovedContainer(t *testing.T) {
	for name, test := range map[string]struct {
		to  host.RecoverChoice
		all bool
	}{
		"one":               {to: host.RecoverPrevious},
		"all, back":         {to: host.RecoverPrevious, all: true},
		"all, keep the new": {to: host.RecoverCurrent, all: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, proxy := proxied(t)
			app := startOldApp(f)
			app.recipe(serve)
			r, p, ids := app.request()
			id := f.id()
			start := call(http.MethodPost, `/containers/[^/]+/start$`)
			var starts atomic.Int32
			// Killed at the first start. Keeping the new ones needs both to
			// be there: then it is killed while it waits for the second.
			keep := test.to == host.RecoverCurrent
			if !app.killDuring(proxy, id, r, p, func(request *http.Request) bool {
				if start(request) {
					return starts.Add(1) == 1 && !keep
				}
				return keep && starts.Load() == 2 && request.Method == http.MethodGet && strings.Contains(request.URL.Path, "/containers/")
			}) {
				t.Fatal("the apply started nothing")
			}
			runEngine(t, f.env, "rm", "-f", app.db+".dill-taken-over")
			if test.all {
				runEngine(t, f.env, "rm", "-f", app.web+".dill-taken-over")
			}
			app.recovers(id, r, test.to)
			// Nothing is left that refuses an up as interrupted.
			_, err := f.h.Plan(f.ctx, f.request())
			switch {
			case !test.all:
				if now, state, _ := app.container(app.web); now != ids[1] || state != "running" {
					t.Fatal("web", now, state)
				}
				app.serves("old-data")
				failure, ok := errors.AsType[*host.Error](err)
				if !ok || failure.Reason != host.ReasonCheckFailed || len(failure.Held) != 1 || failure.Held[0].ID != ids[1] {
					t.Fatalf("planning after the recovery: %v %+v", err, failure)
				}
			case err != nil:
				t.Fatal("planning after the recovery:", err, failureDetail(err))
			}
		})
	}
}

// A second copy that was stopped, and that the engine starts again, is held
// until its restart policy is changed.
func TestHostTakeOverHoldsAStoppedContainerThatStartsAgain(t *testing.T) {
	f := newApplyFixture(t)
	app := startOldApp(f)
	app.recipe(serve)
	runEngine(t, f.env, "rm", "-f", app.db, app.web)
	backup := f.stack + "-copy"
	t.Cleanup(func() { removeNow(f.env, backup) })
	runEngine(t, f.env, "run", "-d", "--name", backup, "--restart", "always", "-v", app.data+":/data", applyImage,
		"sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
	runEngine(t, f.env, "stop", backup)
	_, err := f.h.Plan(f.ctx, f.request())
	failure, ok := errors.AsType[*host.Error](err)
	if !ok || !slices.ContainsFunc(failure.Checks, func(c host.Check) bool {
		return c.Resource.Name == backup && strings.Contains(c.Detail, "restart policy always")
	}) {
		t.Fatalf("planning beside it: %v %+v", err, failure)
	}
	if keepsRestart(t, f.env) {
		removeNow(f.env, backup)
	} else {
		runEngine(t, f.env, "update", "--restart", "no", backup)
	}
	f.plan(f.request())
}
