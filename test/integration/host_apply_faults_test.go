//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/dill/host"
)

// faultRule is a call the proxy cuts or holds.
type faultRule struct {
	match   func(*http.Request) bool
	cut     bool          // otherwise held until released
	times   int32         // how many calls it affects; 0 for all
	armed   atomic.Bool   // a rule does nothing until armed
	hits    atomic.Int32  // calls it affected
	hit     chan struct{} // closed by the first
	release chan struct{} // closing it lets held calls go on
	once    sync.Once
}

func call(method, path string) func(*http.Request) bool {
	re := regexp.MustCompile(path)
	return func(r *http.Request) bool { return r.Method == method && re.MatchString(r.URL.Path) }
}

// faultProxy sits in front of the engine's socket and can cut or hold chosen
// calls, as an engine that dies or stalls would.
type faultProxy struct {
	Socket string // unix:///...
	mu     sync.Mutex
	rules  []*faultRule
}

func newFaultProxy(t *testing.T, target string) *faultProxy {
	t.Helper()
	dir, err := os.MkdirTemp("", "f")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	upstream := &url.URL{Scheme: "http", Host: "engine"}
	socket := strings.TrimPrefix(target, "unix://")
	p := &faultProxy{Socket: "unix://" + path}
	forward := &httputil.ReverseProxy{
		Director:      func(r *http.Request) { r.URL.Scheme, r.URL.Host = upstream.Scheme, upstream.Host },
		FlushInterval: -1,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		rules := append([]*faultRule(nil), p.rules...)
		p.mu.Unlock()
		for _, rule := range rules {
			if !rule.armed.Load() || !rule.match(r) {
				continue
			}
			if n := rule.hits.Add(1); rule.times > 0 && n > rule.times {
				continue
			}
			rule.once.Do(func() { close(rule.hit) })
			if rule.cut {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
				return
			}
			select {
			case <-rule.release:
			case <-r.Context().Done():
				return
			}
			break
		}
		forward.ServeHTTP(w, r)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return p
}

// add makes a rule. It does nothing until it is armed.
func (p *faultProxy) add(match func(*http.Request) bool, cut bool, times int32) *faultRule {
	rule := &faultRule{match: match, cut: cut, times: times, hit: make(chan struct{}), release: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rules = append(p.rules, rule)
	return rule
}

const (
	pathCreate = `/containers/create$`
	pathPull   = `/images/(create|pull)$`
	pathStop   = `/containers/[^/]+/stop$`
	pathInfo   = `/containers/[^/]+/json$`
	pathWait   = `/containers/[^/]+/wait$`
)

func proxied(t *testing.T) (*applyFixture, *faultProxy) {
	var proxy *faultProxy
	f := newApplyFixtureOn(t, func(socket string, o *host.Options) {
		proxy = newFaultProxy(t, socket)
		o.Socket = proxy.Socket
	})
	return f, proxy
}

func (f *applyFixture) apply(r host.Request, p host.Plan) (host.Result, error) {
	return f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
}

func reasonOf(t *testing.T, err error) host.Reason {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) {
		t.Fatal("not a host error:", err)
	}
	return failure.Reason
}

func hookAt(points map[string]func()) func() {
	var mu sync.Mutex
	host.InjectApplyHook(func(point string) {
		mu.Lock()
		f := points[point]
		mu.Unlock()
		if f != nil {
			f()
		}
	})
	return func() { host.InjectApplyHook(nil) }
}

// A request that is cancelled stops, changes nothing more and says what it left.
func TestHostApplyCancel(t *testing.T) {
	f, proxy := proxied(t)
	f.recipe(map[string]string{"web": sleeper(`healthcheck { test = new ExecTest { argv { "false" } }; interval = 1.s; retries = 100 }`)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = time.Minute
	p := f.plan(r)

	// Cancelled during a pull, before the first change: nothing is changed.
	r.Pull = host.PullAlways
	pull := proxy.add(call(http.MethodPost, pathPull), false, 0)
	pull.armed.Store(true)
	pulling := f.plan(r)
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	var res host.Result
	var err error
	go func() {
		defer close(done)
		res, err = f.h.Apply(ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: pulling.Digest}, nil)
	}()
	<-pull.hit
	cancel()
	<-done
	pull.armed.Store(false)
	if reasonOf(t, err) != host.ReasonCancelled || res.Outcome != host.OutcomeCancelled || len(res.Resources) != 0 {
		t.Fatal("cancel during a pull:", err, res)
	}
	r.Pull = ""

	// Cancelled while the service starts up: it is started and kept, and the
	// result says its health was not checked.
	ctx, cancel = context.WithCancel(f.ctx)
	stop := hookAt(map[string]func(){"started": func() { time.AfterFunc(4*time.Second, cancel) }})
	defer stop()
	res, err = f.h.Apply(ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	cancel()
	if reasonOf(t, err) != host.ReasonCancelled || res.Outcome != host.OutcomeCancelled {
		t.Fatal("cancel during a health wait:", err, res)
	}
	web := serviceResult(res, "web")
	if web == nil || web.State != host.ResourceFailed || web.Detail != "started, health not checked" || web.ContainerID == "" {
		t.Fatal("web", web)
	}
	if state := containerState(t, f.env, web.ContainerID); state != "running" {
		t.Fatal("the cancelled request removed the container:", state)
	}
	// Nothing is blocked: a cancel with every step known is not an unknown.
	if _, err := f.h.Status(f.ctx, res.RequestID); err != nil {
		t.Fatal(err)
	}
}

// What an engine that stops answering leaves.
func TestHostApplyNoAnswer(t *testing.T) {
	f, proxy := proxied(t)
	f.recipe(map[string]string{"web": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "one"}
	if res, err := f.apply(r, f.plan(r)); err != nil {
		t.Fatal(err, res)
	}
	r.Recipe.Variables = map[string]string{"VALUE": "two"}
	p := f.plan(r)
	stopCall := proxy.add(call(http.MethodPost, pathStop), true, 0)
	stop := hookAt(map[string]func(){"started": func() { stopCall.armed.Store(true) }})
	defer stop()
	res, err := f.apply(r, p)
	if reasonOf(t, err) != host.ReasonEngineUnavailable || res.Outcome != host.OutcomeUnknown {
		t.Fatal("cut stop:", err, res)
	}
	web := serviceResult(res, "web")
	if web == nil || web.State != host.ResourceUnknown {
		t.Fatal("web", web)
	}
	// An unknown outcome blocks the stack until someone has looked.
	stopCall.armed.Store(false)
	_, err = f.apply(r, f.plan(r))
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonStackBlocked || failure.BlockingRequestID != res.RequestID {
		t.Fatal("blocked stack:", err)
	}
	if _, err := f.h.Acknowledge(f.ctx, res.RequestID); err != nil {
		t.Fatal(err)
	}
	stop()
	if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("after the acknowledgement:", err, res)
	}
}

// A read the engine does not answer for a moment is retried, not an outcome.
func TestHostApplyRetriesReads(t *testing.T) {
	f, proxy := proxied(t)
	f.recipe(map[string]string{"web": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p := f.plan(r)
	cuts := proxy.add(call(http.MethodGet, pathInfo), true, 4)
	stop := hookAt(map[string]func(){"started": func() { cuts.armed.Store(true) }})
	defer stop()
	res, err := f.apply(r, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded || cuts.hits.Load() == 0 {
		t.Fatal(err, res, cuts.hits.Load())
	}
}

// A job whose result the engine does not give is unknown.
func TestHostApplyUnknownJob(t *testing.T) {
	f, proxy := proxied(t)
	jobs := `jobs { ["seed"] { image = "` + applyImage + `"; command = List("true") } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { afterUp { new { job = "seed" } } }`)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = 8 * time.Second
	p := f.plan(r)
	wait := proxy.add(call(http.MethodPost, pathWait), true, 0)
	stop := hookAt(map[string]func(){"started": func() { wait.armed.Store(true) }})
	defer stop()
	res, err := f.apply(r, p)
	if res.Outcome != host.OutcomeUnknown || reasonOf(t, err) == host.ReasonJobFailed {
		t.Fatal(err, res)
	}
	if job := resultOf(res, host.JobRun, "seed"); job == nil || job.State != host.ResourceUnknown {
		t.Fatal("job", job, res)
	}
}

// What the injected points do: a panic, a race, a changed world.
func TestHostApplyInjected(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(""), "old": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p := f.plan(r)

	// A panic while the resources are listed is recorded as declined, and the
	// next request is not held up by the one that panicked.
	stop := hookAt(map[string]func(){"build": func() { panic("planted-value") }})
	res, err := f.apply(r, p)
	stop()
	if reasonOf(t, err) != host.ReasonInternal || res.Outcome != host.OutcomeDeclined || strings.Contains(fmt.Sprint(res, err), "planted") {
		t.Fatal("panic in build:", err, res)
	}

	// Two requests for one stack: the second is told it is busy, and the first
	// is not disturbed.
	locked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	stop = hookAt(map[string]func(){"locked": func() { once.Do(func() { close(locked); <-release }) }})
	first := make(chan host.Result, 1)
	go func() {
		res, _ := f.apply(r, p)
		first <- res
	}()
	<-locked
	if _, err := f.apply(r, p); reasonOf(t, err) != host.ReasonStackBusy {
		t.Fatal("second request:", err)
	}
	close(release)
	if res := <-first; res.Outcome != host.OutcomeSucceeded {
		t.Fatal("first request:", res)
	}
	stop()

	// A container that goes between the second plan and the first change is a
	// changed review.
	r.Recipe.Variables = map[string]string{"VALUE": "y"}
	p = f.plan(r)
	var oldID string
	for _, c := range f.plan(r).Changes {
		if c.Resource.Kind == host.Container && c.Resource.Service == "old" {
			oldID = c.Resource.Name
		}
	}
	stop = hookAt(map[string]func(){"gated": func() { runEngine(t, f.env, "rm", "-f", oldID) }})
	res, err = f.apply(r, p)
	stop()
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal("drift:", err, res)
	}

	// A container that took a name after it was read is not touched.
	r.Recipe.Variables = map[string]string{"VALUE": "z"}
	f.recipe(map[string]string{"web": sleeper(""), "old": sleeper("")})
	p = f.plan(r)
	if res, err := f.apply(r, p); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, res)
	}
	r.Recipe.Variables = map[string]string{"VALUE": "w"}
	p = f.plan(r)
	var web string
	for _, c := range p.Changes {
		if c.Resource.Kind == host.Container && c.Resource.Service == "web" {
			web = c.Resource.Name
		}
	}
	var replacement string
	stop = hookAt(map[string]func(){"started": func() {
		runEngine(t, f.env, "rm", "-f", web)
		replacement = runEngine(t, f.env, "run", "-d", "--name", web, "--label", "dill.managed=true", "--label", "dill.stack="+f.stack,
			"--label", "dill.service=web", applyImage, "sleep", "300")
	}})
	res, err = f.apply(r, p)
	stop()
	t.Cleanup(func() { runEngineRaw(t, f.env, "rm", "-f", "-t", "0", web) })
	if res.Outcome != host.OutcomeFailed && res.Outcome != host.OutcomeUnknown || err == nil {
		t.Fatal("replaced container:", err, res)
	}
	if replacement == "" || containerState(t, f.env, replacement) != "running" {
		t.Fatal("Apply touched a container it had not read")
	}
}

// What a state folder that cannot be written does.
func TestHostApplyStateFolder(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p := f.plan(r)
	state := f.options.StateDir
	readOnly := func() { os.Chmod(state, 0o500) }
	writable := func() { os.Chmod(state, 0o700) }
	defer writable()

	// At admission nothing is recorded and nothing runs.
	readOnly()
	if _, err := f.apply(r, p); reasonOf(t, err) != host.ReasonStateUnavailable {
		t.Fatal("admit:", err)
	}
	writable()

	// At the start of the request nothing has been changed.
	stop := hookAt(map[string]func(){"gated": readOnly})
	res, err := f.apply(r, p)
	stop()
	writable()
	if reasonOf(t, err) != host.ReasonStateUnavailable {
		t.Fatal("start:", err, res)
	}
	if got, err := f.h.Status(f.ctx, res.RequestID); err == nil && got.Outcome != host.OutcomeDeclined && got.Outcome != host.OutcomeRunning {
		t.Fatal("start record:", got)
	}

	// After the start the engine is changed and the record cannot follow: the
	// outcome is unknown, and the stack stays blocked until it is looked at.
	stop = hookAt(map[string]func(){"started": readOnly})
	res, err = f.apply(r, p)
	stop()
	writable()
	if reasonOf(t, err) != host.ReasonStateUnavailable {
		t.Fatal("update:", err, res)
	}
	got, err := f.h.Status(f.ctx, res.RequestID)
	if err != nil || got.Outcome != host.OutcomeUnknown {
		t.Fatal("record after an update that failed:", got, err)
	}
	if _, err := f.h.Acknowledge(f.ctx, got.RequestID); err != nil {
		t.Fatal(err)
	}
}

// What a process that is killed leaves.
func TestHostApplyKilled(t *testing.T) {
	for _, point := range []string{"pull", "create", "recreate"} {
		t.Run(point, func(t *testing.T) {
			f, proxy := proxied(t)
			f.recipe(map[string]string{"web": sleeper("")})
			r := f.request()
			r.Recipe.Variables = map[string]string{"VALUE": "x"}
			if point == "recreate" {
				// The old container is there, and is stopped by the request.
				f.up(t)
				r.Recipe.Variables = map[string]string{"VALUE": "y"}
			} else {
				r.Pull = host.PullAlways
			}
			p := f.plan(r)
			pattern := map[string]string{"pull": pathPull, "create": pathCreate, "recreate": `/containers/[^/]+/stop$`}[point]
			held := proxy.add(call(http.MethodPost, pattern), false, 0)
			held.armed.Store(true)
			id := f.id()
			child := f.startChild(id, r, p)
			select {
			case <-held.hit:
			case <-time.After(2 * time.Minute):
				child.Process.Kill()
				t.Fatal("the child never reached the call")
			}
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			child.Wait()
			held.armed.Store(false)
			close(held.release)

			got, err := f.h.Status(f.ctx, id)
			if err != nil || got.Reason != host.ReasonInterrupted {
				t.Fatal("status of a killed request:", got, err)
			}
			if point == "pull" {
				// Nothing was changed, so nothing is blocked.
				if got.Outcome != host.OutcomeDeclined {
					t.Fatal(got)
				}
				return
			}
			if got.Outcome != host.OutcomeUnknown {
				t.Fatal(got)
			}
			// The first create is the engine's probe of the spec, before the
			// service's own step begins: nothing of the service was touched.
			// In a recreate the old container is being stopped: that step had
			// begun, so it is unknown and not "not attempted".
			web := serviceResult(got, "web")
			want := map[string]host.ResourceState{"create": host.ResourceNotAttempted, "recreate": host.ResourceUnknown}[point]
			if web == nil || web.State != want || want == host.ResourceUnknown && web.Reason != host.ReasonInterrupted {
				t.Fatal("the step that was running:", web, got.Resources)
			}
			for _, item := range got.Resources {
				if item.Resource.Kind == host.Container && item.Resource.Service != "web" {
					t.Fatal("a container that was not touched", item)
				}
			}
			if _, err := f.apply(r, f.plan(r)); reasonOf(t, err) != host.ReasonStackBlocked {
				t.Fatal("the stack of a killed request is not blocked:", err)
			}
			if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal("after the acknowledgement:", err, res)
			}
		})
	}
}

// The child that kills itself at a named point of Apply.
func TestHostApplyKilledAt(t *testing.T) {
	for _, point := range []string{"started", "finishing"} {
		t.Run(point, func(t *testing.T) {
			f := newApplyFixture(t)
			f.recipe(map[string]string{"web": sleeper("")})
			r := f.request()
			r.Recipe.Variables = map[string]string{"VALUE": "x"}
			p := f.plan(r)
			id := f.id()
			child := f.startChild(id, r, p, "DILL_APPLY_DIE_AT="+point)
			child.Wait()
			got, err := f.h.Status(f.ctx, id)
			if err != nil || got.Outcome != host.OutcomeUnknown || got.Reason != host.ReasonInterrupted {
				t.Fatal("status of a killed request:", got, err)
			}
			if _, err := f.apply(r, f.plan(r)); reasonOf(t, err) != host.ReasonStackBlocked {
				t.Fatal("the stack of a killed request is not blocked:", err)
			}
			if _, err := f.h.Acknowledge(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			// Nothing more is needed: the record says what it can, and the next
			// request sees the stack as it is.
			if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal("after the acknowledgement:", err, res)
			}
		})
	}
}

// startChild runs Apply in a process of its own, which the test can kill.
func (f *applyFixture) startChild(id string, r host.Request, p host.Plan, env ...string) *exec.Cmd {
	f.t.Helper()
	data, err := json.Marshal(childJob{Options: f.options, Request: host.ApplyRequest{RequestID: id, Request: r, Digest: p.Digest}})
	if err != nil {
		f.t.Fatal(err)
	}
	file := filepath.Join(f.t.TempDir(), "job.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostApplyChild$")
	cmd.Env = append(append(os.Environ(), "DILL_APPLY_CHILD="+file), env...)
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

type childJob struct {
	Options host.Options
	Request host.ApplyRequest
}

// TestHostApplyChild is the other process: it applies one request and exits.
func TestHostApplyChild(t *testing.T) {
	file := os.Getenv("DILL_APPLY_CHILD")
	if file == "" {
		t.Skip("runs only as the child of TestHostApplyKilled")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var job childJob
	if err := json.Unmarshal(data, &job); err != nil {
		t.Fatal(err)
	}
	if point := os.Getenv("DILL_APPLY_DIE_AT"); point != "" {
		host.InjectApplyHook(func(at string) {
			if at == point {
				syscall.Kill(os.Getpid(), syscall.SIGKILL)
			}
		})
	}
	ctx := context.Background()
	h, err := host.Open(ctx, job.Options)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.Apply(ctx, job.Request, nil)
}

// An image tag that moves while Apply works never puts an unreviewed image to
// work: the old container keeps running, and a new one is not started.
func TestHostApplyImageMoved(t *testing.T) {
	f := newApplyFixture(t)
	const tag = "localhost/dill-it-moved:1"
	runEngine(t, f.env, "pull", "docker.io/library/busybox:1.35")
	runEngine(t, f.env, "pull", applyImage)
	t.Cleanup(func() { runEngineRaw(t, f.env, "rmi", "-f", tag) })
	runEngine(t, f.env, "tag", applyImage, tag)
	service := func(extra string) string {
		return strings.Replace(sleeper(extra), applyImage, tag, 1)
	}
	f.recipe(map[string]string{"web": service("")})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "one"}
	first, err := f.apply(r, f.plan(r))
	if err != nil {
		t.Fatal(err, first)
	}
	oldID := serviceResult(first, "web").ContainerID

	// web is replaced and extra is new, both from the tag, which moves once the
	// request is running.
	f.recipe(map[string]string{"web": service(""), "extra": service("")})
	r.Recipe.Variables = map[string]string{"VALUE": "two"}
	p := f.plan(r)
	stop := hookAt(map[string]func(){"started": func() { runEngine(t, f.env, "tag", "docker.io/library/busybox:1.35", tag) }})
	res, err := f.apply(r, p)
	stop()
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeFailed {
		t.Fatal("moved tag:", err, res)
	}
	web := serviceResult(res, "web")
	if web == nil || web.State != host.ResourceFailed || !strings.Contains(web.Detail, "keeps running") {
		t.Fatal("web", web)
	}
	if state := containerState(t, f.env, oldID); state != "running" {
		t.Fatal("the old container was stopped:", state)
	}
	// The new container was removed before it ran.
	if extra := serviceResult(res, "extra"); extra != nil && extra.State == host.ResourceDone {
		t.Fatal("extra", extra)
	}
	if names := stackContainerNames(t, f.env, f.stack); strings.Contains(names, "_extra") {
		t.Fatal("a container was left that never ran:", names)
	}
}

// A secret file written after the recipe was read and before the lock is taken
// is a changed review: what was reviewed is not what would be mounted.
func TestHostApplySecretChanged(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) { o.SecretsDir = filepath.Join(dir, "secrets") })
	grant := host.SecretGrant{Name: "api", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	service := sleeper(fmt.Sprintf(`secrets { new { name = "api"; target = "/run/secrets/api"; uid = %d; gid = %d } }`, grant.UID, grant.GID))
	f.recipeWith(fmt.Sprintf(`name = %q; secrets { new { name = "api" } }`, f.stack), map[string]string{"web": service})
	if err := f.h.WriteSecret(f.ctx, f.stack, grant, []byte("one")); err != nil {
		t.Fatal(err)
	}
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p, err := f.h.Plan(f.ctx, r)
	if err != nil {
		if reasonOf(t, err) == host.ReasonSecretFilesUnsupported {
			t.Skip("the engine cannot mount secret files")
		}
		t.Fatal(err, failureDetail(err))
	}
	stop := hookAt(map[string]func(){"evaluated": func() {
		if err := f.h.WriteSecret(f.ctx, f.stack, grant, []byte("two")); err != nil {
			t.Error(err)
		}
	}})
	res, err := f.apply(r, p)
	stop()
	if reasonOf(t, err) != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined {
		t.Fatal("secret written between the recipe and the lock:", err, res)
	}
	if names := stackContainerNames(t, f.env, f.stack); names != "" {
		t.Fatal("the declined request changed the stack:", names)
	}
}

// The caller's deadline is a cancel: nothing is removed. Dill's own timeout for
// health is a failure, and removes what the request created (see
// TestHostApplyFailures).
func TestHostApplyCallerDeadline(t *testing.T) {
	f := newApplyFixture(t)
	f.recipe(map[string]string{"web": sleeper(`healthcheck { test = new ExecTest { argv { "false" } }; interval = 1.s; retries = 100 }`)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	r.Timeout = time.Minute
	p := f.plan(r)
	ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
	defer cancel()
	res, err := f.h.Apply(ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, nil)
	if reasonOf(t, err) != host.ReasonTimeout || res.Outcome != host.OutcomeCancelled {
		t.Fatal("caller deadline:", err, res)
	}
	web := serviceResult(res, "web")
	if web == nil || web.Detail != "started, health not checked" || web.ContainerID == "" {
		t.Fatal("web", web)
	}
	if state := containerState(t, f.env, web.ContainerID); state != "running" {
		t.Fatal("the deadline removed the container:", state)
	}
}

// A job whose start the engine does not answer may be running: unknown.
func TestHostApplyJobStartCut(t *testing.T) {
	f, proxy := proxied(t)
	jobs := `jobs { ["seed"] { image = "` + applyImage + `"; command = List("true") } }`
	f.recipeWith(jobs, map[string]string{"web": sleeper(`hooks { afterUp { new { job = "seed" } } }`)})
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p := f.plan(r)
	start := proxy.add(call(http.MethodPost, `/containers/[^/]+/start$`), true, 0)
	arm := func(e host.Event) {
		if e.Kind == host.EventResourceStarted && e.Resource != nil && e.Resource.Kind == host.JobRun {
			start.armed.Store(true)
		}
	}
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: p.Digest}, arm)
	if res.Outcome != host.OutcomeUnknown || reasonOf(t, err) == host.ReasonJobFailed || start.hits.Load() == 0 {
		t.Fatal(err, res, start.hits.Load())
	}
	if job := resultOf(res, host.JobRun, "seed"); job == nil || job.State != host.ResourceUnknown {
		t.Fatal("job", job)
	}
}
