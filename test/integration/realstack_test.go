//go:build integration

// Real stacks, shaped like the ones on a homelab host, on a real engine. The
// recipes are in realstack/. They run only when asked for, with make
// realstack-test: DILL_REALSTACK=short runs S2, S3, S7 and S11, and full runs
// all of them.
//
// Every case ends as a pass, as an expected refusal with its message, or as a
// known gap that asserts what dill does wrong today, so that it fails once the
// gap is fixed.

package integration

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// stackRequest is one mutating request. Its fields are those of host.Request.
type stackRequest struct {
	action        string // up, down, stop, start, restart or job
	services      []string
	noDeps        bool
	prune         bool
	forceRecreate bool
	pull          string
	job           string
	timeout       string // the test timeout when empty
	// noRecipe acts on a whole stack by its ownership labels alone.
	noRecipe bool
}

// stackPlan is what a request would do. Services without a change are left out.
type stackPlan struct {
	changes map[string]string   // service: create, recreate or remove
	fields  map[string][]string // service: the fields that differ
	kept    map[string][]string // service: the anonymous volumes a replacement keeps
}

// stackRunner drives one stack. The recipes and checks know only this, so a
// runner on the host package can replace the CLI. vars are the only values a
// recipe reads. Errors carry dill's message.
type stackRunner interface {
	Plan(vars map[string]string, prune bool) (stackPlan, error)
	// Do returns what dill printed.
	Do(vars map[string]string, request stackRequest) (string, error)
	// Interrupt runs request and kills dill as soon as ready reports true.
	Interrupt(vars map[string]string, request stackRequest, ready func() bool) error
	// WriteSecret stores a secret file of the stack.
	WriteSecret(name string, uid, gid int, value string) error
}

type cliRunner struct {
	bin, recipe, engine, stack string
}

func (r cliRunner) command(vars map[string]string, args ...string) *exec.Cmd {
	cmd := exec.Command(r.bin, args...)
	cmd.Env = os.Environ()
	for name, value := range vars {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

func (r cliRunner) args(request stackRequest) []string {
	args := []string{"-f", r.recipe}
	if request.noRecipe {
		args = []string{"--engine", r.engine, "-p", r.stack}
	}
	args = append(args, "--timeout", cmp.Or(request.timeout, testTimeout()), request.action)
	if request.noDeps {
		args = append(args, "--no-deps")
	}
	if request.prune {
		args = append(args, "--prune")
	}
	if request.forceRecreate {
		args = append(args, "--force-recreate")
	}
	if request.pull != "" {
		args = append(args, "--pull", request.pull)
	}
	if request.job != "" {
		args = append(args, request.job)
	}
	return append(args, request.services...)
}

func (r cliRunner) Do(vars map[string]string, request stackRequest) (string, error) {
	raw, err := r.command(vars, r.args(request)...).CombinedOutput()
	// The log quotes an error message and escapes the quotes in it.
	out := strings.ReplaceAll(string(raw), `\"`, `"`)
	if err != nil {
		return out, fmt.Errorf("dill %s: %w\n%s", request.action, err, out)
	}
	return out, nil
}

func (r cliRunner) Plan(vars map[string]string, prune bool) (stackPlan, error) {
	args := []string{"-f", r.recipe, "plan", "--format", "json"}
	if prune {
		args = append(args, "--prune")
	}
	cmd := r.command(vars, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Exit 1 with a plan means there are changes.
	runErr := cmd.Run()
	var result struct {
		Error   string `json:"error"`
		Changes []struct {
			Service string `json:"service"`
			Kind    string `json:"kind"`
			Diffs   []struct {
				Field string `json:"field"`
			} `json:"diffs"`
			Kept []struct {
				Name string `json:"name"`
			} `json:"keptVolumes"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Error != "" {
		return stackPlan{}, fmt.Errorf("dill plan: %v: %s%s", runErr, stdout.String(), stderr.String())
	}
	plan := stackPlan{changes: map[string]string{}, fields: map[string][]string{}, kept: map[string][]string{}}
	for _, change := range result.Changes {
		if change.Kind == "noop" {
			continue
		}
		plan.changes[change.Service] = change.Kind
		for _, diff := range change.Diffs {
			plan.fields[change.Service] = append(plan.fields[change.Service], diff.Field)
		}
		for _, volume := range change.Kept {
			plan.kept[change.Service] = append(plan.kept[change.Service], volume.Name)
		}
	}
	return plan, nil
}

func (r cliRunner) Interrupt(vars map[string]string, request stackRequest, ready func() bool) error {
	cmd := r.command(vars, r.args(request)...)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.After(2 * time.Minute)
	for !ready() {
		select {
		case err := <-done:
			return fmt.Errorf("dill ended before it could be killed: %v\n%s", err, output.String())
		case <-deadline:
			_ = cmd.Process.Kill()
			<-done
			return fmt.Errorf("not ready in time\n%s", output.String())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		return err
	}
	<-done
	return nil
}

func (r cliRunner) WriteSecret(name string, uid, gid int, value string) error {
	cmd := r.command(nil, "--engine", r.engine, "secrets", "write", "-p", r.stack,
		"--name", name, "--uid", strconv.Itoa(uid), "--gid", strconv.Itoa(gid), "--mode", "0400")
	cmd.Stdin = strings.NewReader(value)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("dill secrets write: %w\n%s", err, out)
	}
	return nil
}

type engineFacts struct {
	name     string
	rootless bool
	major    int
}

func realStackEngine(t *testing.T) engineFacts {
	t.Helper()
	facts := engineFacts{name: integrationEnv(t).engine}
	var version string
	if facts.name == "docker" {
		facts.rootless = strings.Contains(runEngine(t, facts.name, "info", "--format", "{{json .SecurityOptions}}"), "name=rootless")
		version = runEngine(t, facts.name, "version", "--format", "{{.Server.Version}}")
	} else {
		facts.rootless = runEngine(t, facts.name, "info", "--format", "{{.Host.Security.Rootless}}") == "true"
		version = runEngine(t, facts.name, "version", "--format", "{{.Client.Version}}")
	}
	major, err := strconv.Atoi(strings.Split(version, ".")[0])
	if err != nil {
		t.Fatalf("engine version %q: %v", version, err)
	}
	facts.major = major
	t.Logf("%s %s, rootless=%v", facts.name, version, facts.rootless)
	return facts
}

// realStack is one recipe deployed under a unique stack name.
type realStack struct {
	t      *testing.T
	engine engineFacts
	name   string
	dir    string // the project: the recipe, the schema and its bind sources
	vars   map[string]string
	runner stackRunner
	bin    string
}

// newRealStack copies the recipe and the schema into a new project directory,
// so that nothing outside it is evaluated.
func newRealStack(t *testing.T, engine engineFacts, recipe string) *realStack {
	t.Helper()
	root := repoRoot(t)
	// The engine reports bind sources with links resolved.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{
		filepath.Join(root, "dill.pkl"):                           "dill.pkl",
		filepath.Join(root, "test/integration/realstack", recipe): recipe,
	} {
		body, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name := fmt.Sprintf("rs-%s-%d", strings.SplitN(recipe, ".", 2)[0], time.Now().UnixNano()%1e10)
	s := &realStack{
		t: t, engine: engine, name: name, dir: dir, bin: dillBinary(t, root),
		vars: map[string]string{"RS_STACK": name, "RS_ENGINE": engine.name},
	}
	s.runner = cliRunner{bin: s.bin, recipe: filepath.Join(dir, recipe), engine: engine.name, stack: name}
	s.cleanup()
	return s
}

var anonymousVolume = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *realStack) anonymousVolumes(filters ...string) []string {
	s.t.Helper()
	args := []string{"volume", "ls", "-q"}
	for _, filter := range filters {
		args = append(args, "--filter", filter)
	}
	return slices.DeleteFunc(strings.Fields(runEngine(s.t, s.engine.name, args...)),
		func(name string) bool { return !anonymousVolume.MatchString(name) })
}

// cleanup removes what this stack left behind, including what dill keeps on
// purpose. The engine is a disposable one.
func (s *realStack) cleanup() {
	before := s.anonymousVolumes()
	s.t.Cleanup(func() {
		t := s.t
		if os.Getenv("DILL_TEST_KEEP") == "1" && t.Failed() {
			t.Logf("keeping failed stack %s", s.name)
			return
		}
		engine := func(args ...string) string {
			out, _ := runEngineRaw(t, s.engine.name, args...)
			return out
		}
		for _, filter := range []string{"label=dill.stack=" + s.name, "label=dill.job-stack=" + s.name, "label=com.docker.compose.project=" + s.name} {
			// Sharers of a network namespace have to go before its owner.
			for range 2 {
				for _, id := range strings.Fields(engine("ps", "-aq", "--filter", filter)) {
					engine("rm", "-f", id)
				}
			}
		}
		for _, kind := range []string{"network", "volume"} {
			for _, name := range strings.Fields(engine(kind, "ls", "--format", "{{.Name}}")) {
				if name == s.name || strings.HasPrefix(name, s.name+"_") || strings.HasPrefix(name, s.name+"-") {
					engine(kind, "rm", name)
				}
			}
		}
		for _, name := range s.anonymousVolumes("dangling=true") {
			if !slices.Contains(before, name) {
				engine("volume", "rm", name)
			}
		}
	})
}

func (s *realStack) container(service string) string { return s.name + "_" + service }

func (s *realStack) engineRun(args ...string) string {
	s.t.Helper()
	return runEngine(s.t, s.engine.name, args...)
}

func (s *realStack) inspect(service, format string) string {
	s.t.Helper()
	return s.engineRun("inspect", "--format", format, s.container(service))
}

// identity changes when a container is replaced or started again.
func (s *realStack) identity(service string) string {
	s.t.Helper()
	return s.inspect(service, "{{.Id}} {{.State.StartedAt}}")
}

func (s *realStack) identities(services ...string) map[string]string {
	s.t.Helper()
	out := map[string]string{}
	for _, service := range services {
		out[service] = s.identity(service)
	}
	return out
}

func (s *realStack) assertSame(before map[string]string) {
	s.t.Helper()
	for service, identity := range before {
		if got := s.identity(service); got != identity {
			s.t.Errorf("service %s was replaced or restarted: %s, was %s", service, got, identity)
		}
	}
}

func (s *realStack) exec(service, script string) string {
	s.t.Helper()
	return s.engineRun("exec", s.container(service), "sh", "-c", script)
}

func (s *realStack) stackContainers() []string {
	s.t.Helper()
	names := strings.Fields(s.engineRun("ps", "-a", "--filter", "label=dill.stack="+s.name, "--format", "{{.Names}}"))
	slices.Sort(names)
	return names
}

// eventually retries what an engine or a port forwarder takes a moment to do.
func (s *realStack) eventually(what string, check func() error) {
	s.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (s *realStack) do(request stackRequest) string {
	s.t.Helper()
	out, err := s.runner.Do(s.vars, request)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *realStack) up() string {
	s.t.Helper()
	return s.do(stackRequest{action: "up"})
}

// refuse requires the request to fail with the message and to change nothing.
func (s *realStack) refuse(request stackRequest, want string) {
	s.t.Helper()
	before := engineSnapshot(s.t, s.engine.name)
	out, err := s.runner.Do(s.vars, request)
	if err == nil || !strings.Contains(out, want) {
		s.t.Fatalf("%s: want refusal %q, got err=%v\n%s", request.action, want, err, out)
	}
	if after := engineSnapshot(s.t, s.engine.name); after != before {
		s.t.Fatalf("refused %s changed the engine\nbefore:\n%s\nafter:\n%s", request.action, before, after)
	}
}

// down removes the containers. Dill keeps managed networks and reports each
// one by failing, which is what docs/lifecycle-failures.md describes.
func (s *realStack) down() {
	s.t.Helper()
	out, err := s.runner.Do(s.vars, stackRequest{action: "down"})
	if err != nil && !strings.Contains(out, "retained") {
		s.t.Fatal(err)
	}
	if left := s.stackContainers(); len(left) != 0 {
		s.t.Fatalf("down left containers %v\n%s", left, out)
	}
}

func (s *realStack) plan(prune bool) stackPlan {
	s.t.Helper()
	plan, err := s.runner.Plan(s.vars, prune)
	if err != nil {
		s.t.Fatal(err)
	}
	return plan
}

// expectPlan requires exactly these changes; none at all when empty.
func (s *realStack) expectPlan(want map[string]string) stackPlan {
	s.t.Helper()
	plan := s.plan(false)
	if fmt.Sprint(plan.changes) != fmt.Sprint(want) {
		s.t.Fatalf("plan = %v (fields %v), want %v", plan.changes, plan.fields, want)
	}
	return plan
}

func all(verb string, services ...string) map[string]string {
	out := map[string]string{}
	for _, service := range services {
		out[service] = verb
	}
	return out
}

// marker is a file in a volume or bind mount, reached through a service.
type marker struct{ service, dir string }

func (s *realStack) mark(markers []marker) {
	s.t.Helper()
	for _, m := range markers {
		s.engineRun("exec", "--privileged", "--user", "0", s.container(m.service), "sh", "-c", "echo "+s.name+" > "+m.dir+"/marker")
	}
}

func (s *realStack) assertMarkers(markers []marker) {
	s.t.Helper()
	for _, m := range markers {
		if got := s.exec(m.service, "cat "+m.dir+"/marker"); got != s.name {
			s.t.Fatalf("marker in %s of %s = %q: data was lost", m.dir, m.service, got)
		}
	}
}

// volumeFile reads a file of a volume that no service needs to be mounting.
func (s *realStack) volumeFile(volume, file string) string {
	s.t.Helper()
	return s.engineRun("run", "--rm", "-v", volume+":/volume:ro", "docker.io/library/busybox:1.36", "cat", "/volume/"+file)
}

type lifecycle struct {
	services []string
	markers  []marker
	// change edits the variables and returns the plan it must produce.
	change func() map[string]string
	// bringUp deploys from nothing, when a plain up is not enough.
	bringUp func()
	// check runs on each deployed state.
	check func()
}

// run is the lifecycle every stack goes through: plan, up, no changes, one
// change, no changes, down, up again, down.
func (s *realStack) run(l lifecycle) {
	s.t.Helper()
	if l.bringUp == nil {
		l.bringUp = func() { s.up() }
	}
	check := func() {
		s.t.Helper()
		s.assertMarkers(l.markers)
		if l.check != nil {
			l.check()
		}
	}
	s.expectPlan(all("create", l.services...))
	l.bringUp()
	s.expectPlan(nil)
	s.mark(l.markers)
	check()
	if l.change != nil {
		want := l.change()
		before := map[string]string{}
		for _, service := range l.services {
			if want[service] == "" {
				before[service] = s.identity(service)
			}
		}
		s.expectPlan(want)
		s.up()
		s.assertSame(before)
		s.expectPlan(nil)
		check()
	}
	s.down()
	l.bringUp()
	s.expectPlan(nil)
	check()
	s.down()
}

func (s *realStack) startedAt(service string) time.Time {
	s.t.Helper()
	return s.engineTime(s.inspect(service, "{{.State.StartedAt}}"))
}

// engineTime parses what inspect prints: Docker gives RFC 3339, Podman Go's
// own format.
func (s *realStack) engineTime(value string) time.Time {
	s.t.Helper()
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at
		}
	}
	s.t.Fatalf("unknown time %q", value)
	return time.Time{}
}

func httpBody(port int) (string, error) {
	client := http.Client{Timeout: 3 * time.Second}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/index.html", port))
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return strings.TrimSpace(string(body)), err
}

func noDevices(engine engineFacts, service string) string {
	return fmt.Sprintf("service %q: %s adapter does not support device mappings", service, engine.name)
}

func TestRealStacks(t *testing.T) {
	set := os.Getenv("DILL_REALSTACK")
	switch set {
	case "":
		t.Skip("real stacks not requested: run make realstack-test, or set DILL_REALSTACK=short or full")
	case "short", "full":
	default:
		t.Fatalf("DILL_REALSTACK = %q, want short or full", set)
	}
	engine := realStackEngine(t)
	for _, stack := range []struct {
		name, recipe string
		short        bool
		run          func(*testing.T, *realStack)
	}{
		{"S1 media server", "media.pkl", false, realStackMedia},
		{"S2 VPN and downloaders", "vpn.pkl", true, realStackVPN},
		{"S3 app and database", "appdb.pkl", true, realStackAppDB},
		{"S3 undeclared image volume", "anondb.pkl", true, realStackAnonymousVolume},
		{"S4 behind a proxy", "proxy.pkl", false, realStackProxy},
		{"S5 front and back end", "tiers.pkl", false, realStackTiers},
		{"S6 startup order", "order.pkl", false, realStackOrder},
		{"S7 services that exit", "exits.pkl", true, realStackExits},
		{"S8 pulls", "pulls.pkl", false, realStackPulls},
		{"S9 secret files", "secrets.pkl", false, realStackSecrets},
		{"S10 dropping a service", "drop.pkl", false, realStackDrop},
		{"S11 one service", "services.pkl", true, realStackServices},
		{"S12 taking over", "takeover.compose.yaml", false, realStackTakeover},
		{"S12b upgrade", "upgrade.pkl", false, realStackUpgrade},
		{"S13 killed deploy", "crash.pkl", false, realStackKilled},
		// Last: it restarts the engine under everything else.
		{"S14 engine restart", "vpn.pkl", false, realStackEngineRestart},
	} {
		t.Run(stack.name, func(t *testing.T) {
			if !stack.short && set != "full" {
				t.Skip("full set not requested: set DILL_REALSTACK=full")
			}
			stack.run(t, newRealStack(t, engine, stack.recipe))
		})
	}
}

func realStackMedia(t *testing.T, s *realStack) {
	for _, dir := range []string{"config", "media"} {
		if err := os.Mkdir(filepath.Join(s.dir, dir), 0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, "media", "marker"), []byte(s.name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s.engine.name == "podman" {
		s.refuse(stackRequest{action: "up"}, noDevices(s.engine, "media"))
		return
	}
	device := "/dev/media0"
	if s.engine.rootless {
		// Rootless Docker cannot give a device another path: runc fails to
		// create it, as it does for docker run.
		if out, err := s.runner.Do(s.vars, stackRequest{action: "up"}); err == nil || !strings.Contains(out, "configuring container /dev") {
			t.Fatalf("renamed device on a rootless engine: %v\n%s", err, out)
		}
		s.down()
		device = "/dev/net/tun"
		s.vars["RS_DEVICE_PATH"] = device
	}
	s.run(lifecycle{
		services: []string{"index", "media"},
		markers:  []marker{{"media", "/config"}},
		change: func() map[string]string {
			s.vars["RS_VERSION"] = "two"
			return all("recreate", "media")
		},
		check: func() {
			s.assertMarkers([]marker{{"media", "/media"}})
			s.exec("media", "test -c "+device)
			if out, err := runEngineRaw(t, s.engine.name, "exec", s.container("media"), "touch", "/media/written"); err == nil || !strings.Contains(out, "Read-only file system") {
				t.Fatalf("write to the read-only mount: %v %s", err, out)
			}
			// SYS_NICE is capability 23 and the only one left.
			if got := s.exec("media", "grep CapEff /proc/1/status"); !strings.HasSuffix(got, "0000000000800000") {
				t.Fatalf("capabilities = %q", got)
			}
		},
	})
}

func (s *realStack) vpnUp(port int) {
	s.t.Helper()
	namespace := s.exec("vpn", "readlink /proc/self/ns/net")
	for _, service := range []string{"downloader", "indexer"} {
		if got := s.exec(service, "readlink /proc/self/ns/net"); got != namespace {
			s.t.Fatalf("%s is in %s, its owner in %s", service, got, namespace)
		}
	}
	s.eventually("consumers reach the owner and each other on localhost", func() error {
		out, err := runEngineRaw(s.t, s.engine.name, "exec", s.container("indexer"), "sh", "-c",
			"wget -qO- http://127.0.0.1:8080/index.html; wget -qO- http://127.0.0.1:8081/index.html")
		if err != nil || out != "owner\ndownloader" {
			return fmt.Errorf("%v: %q", err, out)
		}
		return nil
	})
	s.eventually("the published port answers", func() error {
		body, err := httpBody(port)
		if err == nil && body != "owner" {
			err = fmt.Errorf("body %q", body)
		}
		return err
	})
}

func vpnVars(t *testing.T, s *realStack) int {
	port := freeHostPort(t)
	s.vars["RS_PORT"] = strconv.Itoa(port)
	if s.engine.name == "docker" {
		s.vars["RS_DEVICE"] = "yes"
	}
	return port
}

func realStackVPN(t *testing.T, s *realStack) {
	port := vpnVars(t, s)
	if s.engine.name == "podman" {
		s.vars["RS_DEVICE"] = "yes"
		s.refuse(stackRequest{action: "up"}, noDevices(s.engine, "vpn"))
		// The rest of the case runs without the device, to cover the shared
		// namespace on Podman.
		delete(s.vars, "RS_DEVICE")
	}
	services := []string{"downloader", "indexer", "vpn"}
	s.run(lifecycle{
		services: services,
		change: func() map[string]string {
			s.vars["RS_OWNER_IMAGE"] = "docker.io/library/busybox:1.37"
			return all("recreate", services...)
		},
		check: func() {
			s.vpnUp(port)
			for _, service := range []string{"downloader", "indexer"} {
				if !s.startedAt(service).After(s.startedAt("vpn")) {
					t.Fatalf("%s started before its owner", service)
				}
				if s.engine.name == "docker" {
					s.exec("vpn", "test -c /dev/net/tun")
				}
			}
		},
	})

	s.crashingOwner()

	// Down without the recipe, which has only the labels to order by.
	s.up()
	out, err := s.runner.Do(s.vars, stackRequest{action: "down", noRecipe: true})
	if s.engine.name == "podman" {
		// Known gap: down without a recipe tries to remove the network owner
		// before the containers sharing its namespace, which Podman refuses.
		if err == nil || !strings.Contains(out, "has dependent containers which must be removed before it") {
			t.Fatalf("down without a recipe no longer fails on the network owner: %v\n%s", err, out)
		}
		if left := s.stackContainers(); !slices.Equal(left, []string{s.container("vpn")}) {
			t.Fatalf("containers left = %v, want the owner", left)
		}
	} else if left := s.stackContainers(); len(left) != 0 {
		t.Fatalf("down without a recipe left %v: %v\n%s", left, err, out)
	}
	s.down()
}

// crashingOwner makes the network owner start crash-looping under consumers
// that are already running.
func (s *realStack) crashingOwner() {
	s.t.Helper()
	s.vars["RS_OWNER_COMMAND"] = "[ -f /tmp/crash ] && exit 1; mkdir -p /www; echo owner > /www/index.html; " +
		"httpd -p 8080 -h /www; while [ ! -f /tmp/crash ]; do sleep 1; done; exit 1"
	s.up()
	s.exec("vpn", "touch /tmp/crash")
	// Nothing in the recipe changed, so there is nothing to do, whether plan
	// looks while the owner runs or between two restarts.
	for n, started := 0, time.Now(); n < 10 || time.Since(started) < 12*time.Second; n++ {
		s.expectPlan(nil)
	}

	// A consumer that must be replaced cannot join the owner, so it stays.
	consumers := []string{"downloader", "indexer"}
	before := map[string]string{}
	for _, service := range consumers {
		before[service] = s.inspect(service, "{{.Id}}")
	}
	s.vars["RS_CONSUMER_VALUE"] = "changed"
	out, err := s.runner.Do(s.vars, stackRequest{action: "up", timeout: "20s"})
	// The consumers wait for a healthy owner, so that is what refuses.
	if err == nil || !strings.Contains(out, `service "vpn" readiness check`) {
		s.t.Fatalf("up with a crash-looping owner: want a refusal naming it, got %v\n%s", err, out)
	}
	for _, service := range consumers {
		if id := s.inspect(service, "{{.Id}}"); id != before[service] {
			s.t.Fatalf("%s was replaced under a crash-looping owner\n%s", service, out)
		}
	}

	// Repairing the owner is enough.
	delete(s.vars, "RS_OWNER_COMMAND")
	s.up()
	s.expectPlan(nil)
	s.down()
	delete(s.vars, "RS_CONSUMER_VALUE")

	// A deploy whose owner crash-loops from the start says so.
	s.vars["RS_OWNER_COMMAND"] = "exit 1"
	if out, err := s.runner.Do(s.vars, stackRequest{action: "up"}); err == nil || !strings.Contains(out, "is crash-looping (exit 1, ") {
		s.t.Fatalf("up with a crash-looping owner: %v\n%s", err, out)
	}
	s.down()
	delete(s.vars, "RS_OWNER_COMMAND")
}

func (s *realStack) jobContainer(job string) string {
	return fmt.Sprintf("dill-job-%x", sha256.Sum256([]byte(s.name+"\x00"+job)))
}

// migrateRefusal is the whole refusal of a manual job that has never run.
func (s *realStack) migrateRefusal() string {
	return fmt.Sprintf(`manual job "migrate" has no successful run of its current revision (last: never run, container %s): run `+"`dill job migrate`"+` first`, s.jobContainer("migrate"))
}

// migrateUp is how a stack with a manual prerequisite is deployed from nothing.
func (s *realStack) migrateUp() {
	s.t.Helper()
	s.refuse(stackRequest{action: "up"}, s.migrateRefusal())
	s.do(stackRequest{action: "up", services: []string{"db"}})
	s.do(stackRequest{action: "job", job: "migrate"})
	s.up()
}

func (s *realStack) query(sql string) string {
	s.t.Helper()
	return s.engineRun("exec", s.container("db"), "psql", "-U", "postgres", "-tAc", sql)
}

func realStackAppDB(t *testing.T, s *realStack) {
	// With the image absent the refusal is worded differently.
	s.engineRun("pull", "docker.io/library/postgres:17-alpine")
	markers := []marker{{"app", "/data"}, {"db", "/var/lib/postgresql/data"}}
	inserted := false
	s.run(lifecycle{
		services: []string{"app", "db"},
		markers:  markers,
		bringUp:  s.migrateUp,
		change: func() map[string]string {
			s.vars["RS_VERSION"] = "two"
			return all("recreate", "app")
		},
		check: func() {
			if !inserted {
				s.query("insert into notes values ('" + s.name + "')")
				inserted = true
			}
			if got := s.query("select body from notes"); got != s.name {
				t.Fatalf("row = %q: data was lost", got)
			}
		},
	})

	// The row survives a recreate of the database itself.
	s.migrateUp()
	before := s.inspect("db", "{{.Id}}")
	s.do(stackRequest{action: "up", services: []string{"db"}, noDeps: true, forceRecreate: true})
	if s.inspect("db", "{{.Id}}") == before {
		t.Fatal("db was not recreated")
	}
	s.eventually("row after recreating the database", func() error {
		out, err := runEngineRaw(t, s.engine.name, "exec", s.container("db"), "psql", "-U", "postgres", "-tAc", "select body from notes")
		if err != nil || out != s.name {
			return fmt.Errorf("%v: %q", err, out)
		}
		return nil
	})

	// A job's container is removed together with its own anonymous volumes,
	// so job runs leave none behind.
	leaked := len(s.anonymousVolumes())
	for range 2 {
		s.do(stackRequest{action: "job", job: "migrate"})
	}
	if got := len(s.anonymousVolumes()) - leaked; got != 0 {
		t.Fatalf("two job runs left %d anonymous volumes", got)
	}
	s.assertMarkers(markers)
	s.down()
	// Removing a job's volumes removes no others.
	for _, volume := range []string{s.name + "_pgdata", s.name + "-appdata"} {
		if got := s.volumeFile(volume, "marker"); got != s.name {
			t.Fatalf("volume %s lost its marker: %q", volume, got)
		}
	}
}

func realStackAnonymousVolume(t *testing.T, s *realStack) {
	volume := func() string { return s.inspect("db", "{{(index .Mounts 0).Name}}") }
	query := func(sql string) (string, error) {
		return runEngineRaw(t, s.engine.name, "exec", s.container("db"), "psql", "-U", "postgres", "-tAc", sql)
	}
	ready := func() {
		t.Helper()
		s.eventually("database ready", func() error {
			_, err := query("select 1")
			return err
		})
	}
	// survived requires the replacement to mount the same anonymous volume, and
	// the row in it to be readable.
	survived := func(what, old string) {
		t.Helper()
		ready()
		if got := volume(); got != old {
			t.Fatalf("%s: the service mounts %s, not its old anonymous volume %s", what, got, old)
		}
		if out, err := query("select body from kept"); err != nil || out != s.name {
			t.Fatalf("%s: data was lost: %v %q", what, err, out)
		}
	}
	recreate := stackRequest{action: "up", forceRecreate: true}
	s.up()
	ready()
	if out, err := query("create table kept (body text); insert into kept values ('" + s.name + "')"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	old := volume()
	t.Cleanup(func() { _, _ = runEngineRaw(t, s.engine.name, "volume", "rm", old) })

	// The plan names the volume a replacement keeps.
	s.vars["RS_BROKEN"] = "yes"
	if plan := s.expectPlan(all("recreate", "db")); !slices.Equal(plan.kept["db"], []string{old}) {
		t.Fatalf("plan keeps %v, want the anonymous volume %s", plan.kept["db"], old)
	}
	delete(s.vars, "RS_BROKEN")

	s.do(recreate)
	survived("recreate", old)
	s.do(recreate)
	s.do(recreate)
	survived("second recreate", old)

	// A replacement that fails to start is stopped and kept with the data, and
	// the next up continues from it.
	s.vars["RS_BROKEN"] = "yes"
	out, err := s.runner.Do(s.vars, recreate)
	if err == nil || !strings.Contains(out, "the container was kept because it holds data") {
		t.Fatalf("a replacement that fails to start: want it kept, got %v\n%s", err, out)
	}
	if got := volume(); got != old {
		t.Fatalf("the kept container mounts %s, not %s", got, old)
	}
	if state := s.inspect("db", "{{.State.Status}}"); state == "running" || state == "restarting" {
		t.Fatalf("the kept container is %s, want it stopped", state)
	}
	if !volumeExists(t, s.engine.name, old) {
		t.Fatal("the anonymous volume, and with it the data, was deleted")
	}
	delete(s.vars, "RS_BROKEN")
	s.up()
	survived("up after a failed replacement", old)
	if !volumeExists(t, s.engine.name, old) {
		t.Fatal("the anonymous volume, and with it the data, was deleted")
	}
	s.down()
}

func realStackProxy(t *testing.T, s *realStack) {
	volume, network := s.name+"-certs", s.name+"-proxy"
	s.refuse(stackRequest{action: "up"}, fmt.Sprintf(`computing plan: external volume "%s" is missing`, volume))
	s.engineRun("volume", "create", volume)
	s.refuse(stackRequest{action: "up"}, fmt.Sprintf(`external network "%s" (declared as "proxy") does not exist`, network))
	s.engineRun("network", "create", network)
	s.engineRun("run", "--rm", "-v", volume+":/volume", "docker.io/library/busybox:1.36", "sh", "-c", "echo external > /volume/by-hand")
	networkID := func() string { return s.engineRun("network", "inspect", "--format", "{{.ID}}", network) }
	id := networkID()
	s.run(lifecycle{
		services: []string{"web"},
		markers:  []marker{{"web", "/certs"}},
		change: func() map[string]string {
			s.vars["RS_LABEL"] = "web.example"
			return all("recreate", "web")
		},
	})
	if got := s.volumeFile(volume, "by-hand"); got != "external" {
		t.Fatalf("external volume = %q", got)
	}
	if got := s.volumeFile(volume, "marker"); got != s.name {
		t.Fatalf("external volume marker = %q", got)
	}
	if got := networkID(); got != id {
		t.Fatalf("external network replaced: %s, was %s", got, id)
	}
}

func realStackTiers(t *testing.T, s *realStack) {
	if s.engine.name == "podman" && s.engine.major < 5 {
		s.refuse(stackRequest{action: "up"}, "network attachments need Podman 5 or newer")
		return
	}
	resolves := func(alias string) {
		s.eventually("alias "+alias+" resolves", func() error {
			out, err := runEngineRaw(t, s.engine.name, "exec", s.container("api"), "ping", "-c", "1", "-W", "2", alias)
			// A rootless engine may not allow ping, which still resolves first.
			if err != nil && !strings.Contains(out, "PING "+alias+" (") {
				return fmt.Errorf("%v: %s", err, out)
			}
			return nil
		})
	}
	s.run(lifecycle{
		services: []string{"api", "store", "web"},
		markers:  []marker{{"store", "/data"}},
		change: func() map[string]string {
			s.vars["RS_ALIAS"] = "cache"
			return all("recreate", "store")
		},
		check: func() {
			resolves("database")
			if s.vars["RS_ALIAS"] != "" {
				resolves("cache")
			}
			internal := s.engineRun("network", "inspect", "--format", "{{.Internal}}", s.name+"_back")
			if internal != "true" {
				t.Fatalf("back internal = %s", internal)
			}
		},
	})
	// down keeps the stack network and the declared ones.
	s.up()
	out, err := s.runner.Do(s.vars, stackRequest{action: "down"})
	for _, network := range []string{s.name + "_front", s.name + "_back"} {
		s.engineRun("network", "inspect", network)
	}
	// Known gap: down reports only the stack network as retained, and says
	// nothing about the declared ones it keeps.
	if err == nil || !strings.Contains(out, fmt.Sprintf(`network "%s" retained`, s.name)) ||
		strings.Contains(out, s.name+"_front") || strings.Contains(out, s.name+"_back") {
		t.Fatalf("down now reports the retained networks differently: %v\n%s", err, out)
	}
}

func realStackOrder(t *testing.T, s *realStack) {
	services := []string{"app", "cache", "db", "prep"}
	var last string
	s.run(lifecycle{
		services: services,
		markers:  []marker{{"app", "/data"}},
		bringUp: func() {
			last = s.up()
			if !strings.Contains(last, "optional dependency absent") {
				t.Errorf("no warning about the missing optional dependency:\n%s", last)
			}
		},
		change: func() map[string]string {
			s.vars["RS_VERSION"] = "two"
			return all("recreate", "app")
		},
		check: func() {
			want := s.vars["RS_VERSION"]
			if want == "" {
				want = "one"
			}
			s.eventually("app command ran", func() error {
				out, err := runEngineRaw(t, s.engine.name, "exec", s.container("app"), "cat", "/tmp/version")
				if err != nil || out != want {
					return fmt.Errorf("%v: %q", err, out)
				}
				return nil
			})
			if got := s.inspect("prep", "{{.State.Status}} {{.State.ExitCode}}"); got != "exited 0" {
				t.Fatalf("prep = %s", got)
			}
			app := s.startedAt("app")
			if prep := s.engineTime(s.inspect("prep", "{{.State.FinishedAt}}")); app.Before(prep) {
				t.Fatalf("app started %s, before prep finished %s", app, prep)
			}
			// db becomes healthy three seconds after it starts.
			if s.vars["RS_VERSION"] == "" && app.Sub(s.startedAt("db")) < 3*time.Second {
				t.Fatalf("app started %s after db, before it was healthy", app.Sub(s.startedAt("db")))
			}
			if app.Before(s.startedAt("cache")) {
				t.Fatal("app started before cache")
			}
		},
	})
}

func realStackExits(t *testing.T, s *realStack) {
	for _, c := range []struct{ name, exit, restart, want string }{
		{"exit 0", "0", "no", `exited with status 0 and restart policy "no" will not start it again`},
		{"exit 1", "1", "no", `exited with status 1 and restart policy "no" will not start it again`},
		{"exit 1 on-failure", "1", "on-failure", `is crash-looping (exit 1, `},
	} {
		s.vars["RS_EXIT"], s.vars["RS_RESTART"] = c.exit, c.restart
		started := time.Now()
		out, err := s.runner.Do(s.vars, stackRequest{action: "up", forceRecreate: true})
		if err == nil || !strings.Contains(out, c.want) || !strings.Contains(out, `service "oneshot"`) {
			t.Fatalf("%s: want the service and %q, got %v\n%s", c.name, c.want, err, out)
		}
		// Well under the health check's ten minutes and the command's timeout.
		if took := time.Since(started); took > time.Minute {
			t.Fatalf("%s: up took %s", c.name, took)
		}
		s.down()
	}
}

func realStackPulls(t *testing.T, s *realStack) {
	const image = "docker.io/library/busybox:1.34.1"
	const other = "docker.io/library/alpine:3.20"
	s.engineRun("pull", other)
	_, _ = runEngineRaw(t, s.engine.name, "rmi", image)
	t.Cleanup(func() { _, _ = runEngineRaw(t, s.engine.name, "rmi", image) })
	imageID := func() string { return s.inspect("app", "{{.Image}}") }
	var pulled string
	markers := []marker{{"app", "/data"}}
	s.run(lifecycle{
		services: []string{"app"},
		markers:  markers,
		// Move the tag, as a registry update would; "missing" uses what is local.
		change: func() map[string]string {
			pulled = imageID()
			s.engineRun("tag", other, image)
			return all("recreate", "app")
		},
	})
	s.up()
	if imageID() == pulled {
		t.Fatal("the moved tag was not used")
	}
	// "always" pulls the tag back.
	s.do(stackRequest{action: "up", pull: "always"})
	if got := imageID(); got != pulled {
		t.Fatalf("image after --pull always = %s, want %s", got, pulled)
	}
	s.assertMarkers(markers)
	s.down()
	s.engineRun("rmi", image)
	s.vars["RS_PULL"] = "never"
	s.refuse(stackRequest{action: "up"}, `service "app": the engine rejected image (not found by the engine); nothing was stopped or removed`)
}

func realStackSecrets(t *testing.T, s *realStack) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DILL_SECRETS_DIR", filepath.Join(root, "secrets"))
	uid, gid := os.Getuid(), os.Getgid()
	s.vars["RS_UID"], s.vars["RS_GID"] = strconv.Itoa(uid), strconv.Itoa(gid)
	file := filepath.Join(root, "secrets", s.name, "password")
	value := "SENTINEL-" + s.name
	store := func() {
		t.Helper()
		if err := s.runner.WriteSecret("password", uid, gid, value); err != nil {
			t.Fatal(err)
		}
	}
	const unavailable = "SECRET_FILE_UNAVAILABLE: Secret files unavailable: password "
	s.refuse(stackRequest{action: "up"}, unavailable+"(missing).")
	store()
	if s.engine.rootless {
		s.refuse(stackRequest{action: "up"}, "SECRET_FILES_UNSUPPORTED")
		return
	}

	noValue := func(out string) {
		t.Helper()
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
		if strings.Contains(out, "SENTINEL") || strings.Contains(out, sum[:12]) {
			t.Fatalf("a secret value or digest was printed:\n%s", out)
		}
	}
	s.run(lifecycle{
		services: []string{"app", "sidecar"},
		markers:  []marker{{"app", "/data"}},
		bringUp:  func() { noValue(s.up()) },
		change: func() map[string]string {
			value = "SENTINEL-rotated-" + s.name
			store()
			plan := s.plan(false)
			if !slices.Contains(plan.fields["app"], "secret_files") {
				t.Fatalf("plan fields = %v", plan.fields)
			}
			noValue(fmt.Sprint(plan))
			return all("recreate", "app")
		},
		check: func() {
			if got := s.exec("app", "cat /run/secrets/password"); got != value {
				t.Fatalf("the container does not see the file: %q", got)
			}
		},
	})

	s.up()
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	s.refuse(stackRequest{action: "up", forceRecreate: true}, unavailable+"(mode_mismatch).")
	if err := os.Chmod(file, 0o400); err != nil {
		t.Fatal(err)
	}
	s.vars["RS_UID"] = strconv.Itoa(uid + 1)
	s.refuse(stackRequest{action: "up"}, unavailable+"(owner_mismatch).")
	s.vars["RS_UID"] = strconv.Itoa(uid)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	s.refuse(stackRequest{action: "up"}, unavailable+"(missing).")
	s.down()
}

func realStackDrop(t *testing.T, s *realStack) {
	markers := []marker{{"web", "/data"}}
	s.expectPlan(all("create", "recorder", "web", "worker"))
	s.up()
	s.expectPlan(nil)
	s.mark(append(markers, marker{"recorder", "/history"}))
	s.vars["RS_DROP"] = "yes"
	// Known gap: plan says nothing about the orphan unless --prune is given.
	s.expectPlan(nil)
	// A removal is listed under the container's name.
	if got := s.plan(true).changes; fmt.Sprint(got) != fmt.Sprint(all("remove", s.container("recorder"))) {
		t.Fatalf("plan --prune = %v", got)
	}
	before := s.identities("recorder", "web", "worker")
	s.up()
	s.assertSame(before)
	s.do(stackRequest{action: "up", prune: true})
	delete(before, "recorder")
	s.assertSame(before)
	if got := s.stackContainers(); !slices.Equal(got, []string{s.container("web"), s.container("worker")}) {
		t.Fatalf("containers after --prune = %v", got)
	}
	retained := func() {
		t.Helper()
		if got := s.volumeFile(s.name+"_history", "marker"); got != s.name {
			t.Fatalf("the dropped service's volume lost its marker: %q", got)
		}
	}
	retained()
	s.expectPlan(nil)
	s.assertMarkers(markers)
	s.down()
	s.up()
	s.assertMarkers(markers)
	retained()
	s.down()
}

func realStackServices(t *testing.T, s *realStack) {
	s.vars["RS_PORT"] = strconv.Itoa(freeHostPort(t))
	s.run(lifecycle{
		services: []string{"api", "db", "web"},
		markers:  []marker{{"db", "/data"}},
		change: func() map[string]string {
			s.vars["RS_VERSION"] = "two"
			return all("recreate", "web")
		},
	})
	s.up()
	others := s.identities("api", "db")
	web := []string{"web"}

	before := s.identity("web")
	s.do(stackRequest{action: "restart", services: web, noDeps: true})
	if after := s.identity("web"); after == before || strings.Fields(after)[0] != strings.Fields(before)[0] {
		t.Fatalf("restart web: %s, was %s", after, before)
	}
	s.assertSame(others)
	s.do(stackRequest{action: "stop", services: web})
	if got := s.inspect("web", "{{.State.Status}}"); got != "exited" {
		t.Fatalf("stopped web is %s", got)
	}
	s.assertSame(others)
	s.do(stackRequest{action: "start", services: web, noDeps: true})
	if got := s.inspect("web", "{{.State.Status}}"); got != "running" {
		t.Fatalf("started web is %s", got)
	}
	s.assertSame(others)
	s.vars["RS_VERSION"] = "three"
	before = s.inspect("web", "{{.Id}}")
	s.do(stackRequest{action: "up", services: web, noDeps: true})
	if s.inspect("web", "{{.Id}}") == before {
		t.Fatal("up web --no-deps did not recreate web")
	}
	s.assertSame(others)
	s.stoppedPublisher()
	s.assertSame(others)
	s.down()
}

// stoppedPublisher stops web, which publishes a port, and deploys again. A
// stopped service is only to be started.
func (s *realStack) stoppedPublisher() {
	s.t.Helper()
	before := s.inspect("web", "{{.Id}}")
	s.do(stackRequest{action: "stop", services: []string{"web"}})
	s.expectPlan(nil)
	s.up()
	if s.inspect("web", "{{.Id}}") != before {
		s.t.Fatal("up replaced a stopped service that publishes a port")
	}
	if state := s.inspect("web", "{{.State.Status}}"); state != "running" {
		s.t.Fatalf("web is %s after up", state)
	}
}

func realStackTakeover(t *testing.T, s *realStack) {
	root := repoRoot(t)
	importBin := os.Getenv("DILL_IMPORT_BINARY")
	if importBin == "" {
		importBin = filepath.Join(t.TempDir(), "dill-import")
		build := exec.Command("go", "build", "-tags", "containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs", "-o", importBin, "./cmd/dill-import")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building dill-import: %v\n%s", err, out)
		}
	}
	volume, container := s.name+"_data", s.name+"-app-1"
	s.engineRun("volume", "create", volume)
	s.engineRun("run", "-d", "--name", container,
		"--label", "com.docker.compose.project="+s.name, "--label", "com.docker.compose.service=app",
		"-v", volume+":/data", "docker.io/library/busybox:1.36", "sleep", "3600")
	s.engineRun("exec", container, "sh", "-c", "echo "+s.name+" > /data/marker")

	// The project name becomes the stack name.
	source := filepath.Join(s.dir, "takeover.compose.yaml")
	compose, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, append([]byte("name: "+s.name+"\n"), compose...), 0o644); err != nil {
		t.Fatal(err)
	}
	converted := exec.Command(importBin, "compose", "--schema", "dill.pkl", "--pin-volumes", "--compose-project", s.name, source)
	var stderr bytes.Buffer
	converted.Stderr = &stderr
	body, err := converted.Output()
	if err != nil {
		t.Fatalf("dill-import: %v\n%s", err, stderr.String())
	}
	recipe := filepath.Join(s.dir, "imported.pkl")
	// The importer names no engine, and the default is Podman.
	body = bytes.Replace(body, []byte("config {\n"), []byte(fmt.Sprintf("config {\n  engine = %q\n", s.engine.name)), 1)
	if err := os.WriteFile(recipe, body, 0o644); err != nil {
		t.Fatal(err)
	}
	s.runner = cliRunner{bin: s.bin, recipe: recipe, engine: s.engine.name, stack: s.name}

	cutover := func() (string, int) {
		t.Helper()
		out, err := exec.Command(s.bin, "-f", recipe, "cutover", "--compose-project", s.name).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := cutover(); code != 3 || !strings.Contains(out, container) {
		t.Fatalf("cutover with the hand-made container: exit %d\n%s", code, out)
	}
	s.engineRun("rm", "-f", container)
	if out, code := cutover(); code != 0 {
		t.Fatalf("cutover after removing it: exit %d\n%s", code, out)
	}
	s.run(lifecycle{services: []string{"app"}, check: func() { s.assertMarkers([]marker{{"app", "/data"}}) }})
	if got := s.volumeFile(volume, "marker"); got != s.name {
		t.Fatalf("the hand-made volume = %q: data was lost", got)
	}
}

// releasedDill is the v0.24.0 release binary for this platform, with the
// checksum from its SHA256SUMS. DILL_REALSTACK_OLD_BINARY supplies a copy.
func releasedDill(t *testing.T) string {
	t.Helper()
	sums := map[string]string{
		"darwin-amd64": "26e0995706ea18b26cfe81c07be72d6189dc2922535946f384c3d0abd370c467",
		"darwin-arm64": "55a49c0959a282681ab1dd19d14389f8ad0bef25c94864fd0c30ac93d6ee55ff",
		"linux-amd64":  "cb77d58984bef5d9ac9c6d6b4567b57a1ff66a8ebbcac66de0386fce7469037d",
		"linux-arm64":  "efb10f2028596863f2802266d0120e56240a8b9a7a5a509897e9bb3242b4417e",
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	want := sums[platform]
	if want == "" {
		t.Fatalf("no released binary is pinned for %s", platform)
	}
	path := os.Getenv("DILL_REALSTACK_OLD_BINARY")
	var body []byte
	if path != "" {
		var err error
		if body, err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	} else {
		client := http.Client{Timeout: 5 * time.Minute}
		response, err := client.Get("https://github.com/umayr/dill/releases/download/v0.24.0/dill-" + platform)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if body, err = io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("download v0.24.0: %s %v", response.Status, err)
		}
		path = filepath.Join(t.TempDir(), "dill-v0.24.0")
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(body)); got != want {
		t.Fatalf("v0.24.0 checksum = %s, want %s", got, want)
	}
	return path
}

func realStackUpgrade(t *testing.T, s *realStack) {
	current := s.runner.(cliRunner)
	released := current
	released.bin = releasedDill(t)
	port := freeHostPort(t)
	s.vars["RS_PORT"] = strconv.Itoa(port)
	s.vars["RS_PORT_ALL"] = strconv.Itoa(freeHostPort(t))
	s.vars["RS_PORT_UDP"] = strconv.Itoa(freeHostPort(t))
	s.vars["RS_VERSION"] = "one"
	for dir, mode := range map[string]os.FileMode{"config": 0o777, "www": 0o755} {
		path := filepath.Join(s.dir, dir)
		if err := os.Mkdir(path, mode); err != nil {
			t.Fatal(err)
		}
		// The process umask narrows what Mkdir asks for.
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, "www", "index.html"), []byte("owner\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if s.engine.name == "podman" && s.engine.major < 5 {
		// The current build refuses two attachments on Podman 4, as v0.24.0
		// did, before anything is created. The upgrade then runs on one network.
		s.refuse(stackRequest{action: "up"}, fmt.Sprintf(`service "app": 2 network attachments need Podman 5 or newer for name resolution across networks (server is Podman %s)`, s.engineRun("version", "--format", "{{.Server.Version}}")))
		s.vars["RS_ONE_NETWORK"] = "yes"
	}

	s.runner = released
	s.engineRun("pull", "docker.io/library/postgres:17-alpine")
	// Only for the released binary: it cannot start as root where Podman's
	// storage.conf names no runroot. The current build runs without this.
	if s.engine.name == "podman" && !s.engine.rootless {
		conf := filepath.Join(t.TempDir(), "storage.conf")
		body := fmt.Sprintf("[storage]\ndriver=%q\nrunroot=%q\ngraphroot=%q\n",
			s.engineRun("info", "--format", "{{.Store.GraphDriverName}}"),
			s.engineRun("info", "--format", "{{.Store.RunRoot}}"),
			s.engineRun("info", "--format", "{{.Store.GraphRoot}}"))
		if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		s.runner = envRunner{released, map[string]string{"CONTAINERS_STORAGE_CONF": conf}}
	}
	s.migrateUp()
	s.query("insert into notes values ('" + s.name + "')")
	markers := []marker{{"app", "/data"}, {"app", "/config"}, {"legacy", "/var/lib/postgresql/data"}}
	s.mark(markers)
	services := []string{"app", "db", "downloader", "legacy", "vpn"}
	before := s.identities(services...)
	check := func() {
		t.Helper()
		s.assertMarkers(markers)
		if got := s.query("select body from notes"); got != s.name {
			t.Fatalf("row = %q: data was lost", got)
		}
		s.eventually("published port", func() error { _, err := httpBody(port); return err })
	}

	s.runner = current
	s.expectPlan(nil)
	s.up()
	s.assertSame(before)
	check()

	s.vars["RS_VERSION"] = "two"
	delete(before, "app")
	s.expectPlan(all("recreate", "app"))
	s.up()
	s.assertSame(before)
	s.expectPlan(nil)
	check()

	// The current build replaces a container v0.24.0 created and keeps the
	// anonymous volume the image declares.
	legacyVolume := s.inspect("legacy", "{{(index .Mounts 0).Name}}")
	s.vars["RS_LEGACY_VERSION"] = "two"
	delete(before, "legacy")
	if plan := s.expectPlan(all("recreate", "legacy")); !slices.Equal(plan.kept["legacy"], []string{legacyVolume}) {
		t.Fatalf("plan keeps %v, want %s", plan.kept["legacy"], legacyVolume)
	}
	s.up()
	s.assertSame(before)
	if got := s.inspect("legacy", "{{(index .Mounts 0).Name}}"); got != legacyVolume {
		t.Fatalf("legacy mounts %s, not its old anonymous volume %s", got, legacyVolume)
	}
	s.expectPlan(nil)
	check()

	// down then up starts with empty anonymous volumes, as with Compose.
	markers = markers[:2]
	s.down()
	s.migrateUp()
	check()
	s.down()
}

// envRunner adds variables that dill itself, not the recipe, reads.
type envRunner struct {
	cliRunner
	env map[string]string
}

func (r envRunner) Do(vars map[string]string, request stackRequest) (string, error) {
	merged := map[string]string{}
	for _, from := range []map[string]string{vars, r.env} {
		for name, value := range from {
			merged[name] = value
		}
	}
	return r.cliRunner.Do(merged, request)
}

func realStackKilled(t *testing.T, s *realStack) {
	s.expectPlan(all("create", "first", "second"))
	err := s.runner.Interrupt(s.vars, stackRequest{action: "up"}, func() bool {
		out, err := runEngineRaw(t, s.engine.name, "inspect", "--format", "{{.State.Status}}", s.container("first"))
		return err == nil && out == "running"
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.stackContainers(); !slices.Equal(got, []string{s.container("first")}) {
		t.Fatalf("containers after the kill = %v", got)
	}
	markers := []marker{{"first", "/data"}}
	s.mark(markers)
	first := s.identity("first")
	s.expectPlan(all("create", "second"))
	s.up()
	s.assertSame(map[string]string{"first": first})
	s.expectPlan(nil)
	if got := s.stackContainers(); !slices.Equal(got, []string{s.container("first"), s.container("second")}) {
		t.Fatalf("containers after up = %v", got)
	}
	s.assertMarkers(markers)
	s.down()
	s.up()
	s.assertMarkers(markers)
	s.down()
}

func realStackEngineRestart(t *testing.T, s *realStack) {
	restart := os.Getenv("DILL_REALSTACK_ENGINE_RESTART")
	if restart == "" {
		t.Fatal("set DILL_REALSTACK_ENGINE_RESTART to the command that restarts this throwaway engine")
	}
	port := vpnVars(t, s)
	database := newRealStack(t, s.engine, "appdb.pkl")
	s.up()
	database.engineRun("pull", "docker.io/library/postgres:17-alpine")
	database.migrateUp()
	database.query("insert into notes values ('" + database.name + "')")
	s.vpnUp(port)

	if out, err := exec.Command("sh", "-c", restart).CombinedOutput(); err != nil {
		t.Fatalf("restarting the engine: %v\n%s", err, out)
	}
	s.eventually("engine answers", func() error {
		_, err := runEngineRaw(t, s.engine.name, "info")
		return err
	})
	// The restart policies bring every container back on its own.
	for _, stack := range []*realStack{s, database} {
		stack.eventually("all containers running", func() error {
			for _, name := range stack.stackContainers() {
				state, err := runEngineRaw(t, s.engine.name, "inspect", "--format", "{{.State.Status}}", name)
				if err != nil || state != "running" {
					return fmt.Errorf("%s: %v %s", name, err, state)
				}
			}
			return nil
		})
		stack.expectPlan(nil)
	}
	s.vpnUp(port)
	database.eventually("the row is there", func() error {
		out, err := runEngineRaw(t, s.engine.name, "exec", database.container("db"), "psql", "-U", "postgres", "-tAc", "select body from notes")
		if err != nil || out != database.name {
			return fmt.Errorf("%v: %q", err, out)
		}
		return nil
	})
	database.down()
	s.down()
}
