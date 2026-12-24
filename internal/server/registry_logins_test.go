//go:build linux || darwin

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrycheck"
	"github.com/umayr/brine/internal/registrylogin"
)

const (
	loginUser     = "synthetic-reader-41"
	loginPassword = "recognisable-7c21-&-pässword"
)

// loginDeployer is Dill as far as a deploy with logins goes.
type loginDeployer struct {
	agenthost.Deployer
	image string
	mode  atomic.Value // "works", "refused" or "crash"
	crash func()

	mu     sync.Mutex
	logins [][]host.Login
}

func (d *loginDeployer) Info(context.Context) (host.Info, error) {
	return host.Info{API: host.APIVersion, Engine: host.Docker, EngineID: "docker:one", Actions: []host.Action{host.Up}}, nil
}

func (d *loginDeployer) Plan(_ context.Context, r host.Request) (host.Plan, error) {
	p := host.Plan{Stack: r.Stack, Action: host.Up, Digest: "digest",
		Changes: []host.Change{{Resource: host.Resource{Kind: host.Container, Name: "example-web", Service: "web"}, Verb: host.VerbCreate}},
		Images:  []host.PlanImage{{Reference: d.image, Pull: host.PullMissing, Services: []string{"web"}}}}
	if r.Pull != host.PullNever {
		p.Changes = append(p.Changes, host.Change{Resource: host.Resource{Kind: host.Image, Name: d.image}, Verb: host.VerbPull})
	}
	return p, nil
}

func (d *loginDeployer) Apply(ctx context.Context, r host.ApplyRequest, events func(host.Event)) (host.Result, error) {
	d.mu.Lock()
	d.logins = append(d.logins, r.Logins)
	d.mu.Unlock()
	events(host.Event{Seq: 1, RequestID: r.RequestID, Kind: host.EventOperationStarted, Time: time.Now()})
	out := host.Result{RequestID: r.RequestID, Stack: r.Request.Stack, Action: r.Request.Action, Outcome: host.OutcomeSucceeded}
	switch d.mode.Load() {
	case "refused":
		out.Outcome, out.Reason = host.OutcomeFailed, host.ReasonImageUnavailable
		return out, &host.Error{Reason: host.ReasonImageUnavailable, Detail: "pull " + d.image + " with the saved login: the registry refused it"}
	case "crash":
		go d.crash()
		<-ctx.Done()
		return host.Result{}, ctx.Err()
	}
	return out, nil
}

func (d *loginDeployer) Status(context.Context, string) (host.Result, error) {
	return host.Result{}, &host.Error{Reason: host.ReasonNotFound}
}

func (d *loginDeployer) Snapshots(context.Context, string) ([]host.SnapshotRecord, error) {
	return nil, nil
}

type loginEngine struct {
	*hosttest.Engine
	origin registrycheck.Local
}

func (e loginEngine) ImageOrigin(context.Context, string) (registrycheck.Local, error) {
	return e.origin, nil
}

// A saved login goes to the agent for the requests that need it, and is in no
// other file, log, page, answer, audit entry or event, whether it works, is
// refused, the agent dies with it or the registry sends the caller elsewhere.
func TestASavedRegistryLoginIsNowhereElse(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	var logged syncBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	var elsewhere atomic.Int32
	other := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			elsewhere.Add(1)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="elsewhere"`)
		w.WriteHeader(http.StatusUnauthorized)
	}
	var registryMode atomic.Value
	registryMode.Store("works")
	digest := "sha256:" + strings.Repeat("a", 64)
	images := func(w http.ResponseWriter, r *http.Request) {
		if registryMode.Load() == "redirect" {
			http.Redirect(w, r, "https://cdn.registry.example.com"+r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		if registryMode.Load() == "unsafe" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="http://auth.example.net/token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		user, password, _ := r.BasicAuth()
		if registryMode.Load() == "refused" || user != loginUser || password != loginPassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "no "+user+" "+password+" "+r.Header.Get("Authorization"), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", digest)
		w.Header().Set("Content-Length", "2")
	}
	const registry = "registry.example.com:5000"
	hosttest.Network(t, map[string]http.HandlerFunc{"https://" + registry: images, "https://cdn.registry.example.com": other, "http://auth.example.net": other})
	image := registry + "/app:1"

	s, _, _, _ := dispatcherServer(t)
	s.web.EnableImageUpdates(filepath.Join(s.cfg.DataDir, "update-checks.json"))
	agentDir := filepath.Join(s.cfg.DataDir, "local-agent", "snapshots")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eng := loginEngine{hosttest.NewEngine("one", engine.ContainerInfo{Name: "example-web", Stack: "example", ImageID: "sha256:run", Labels: map[string]string{"dill.service": "web"}}),
		registrycheck.Local{RepoDigests: []string{registry + "/app@" + digest}, OS: "linux", Architecture: "amd64"}}
	dill := &loginDeployer{image: image}
	dill.mode.Store("works")
	access := func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
	start := func() {
		service := &agenthost.Service{Version: "test", Engine: eng, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Access: access, Logf: log.Printf}
		service.EnableDeploy(&agenthost.Deploying{Deployer: dill, Snapshots: agentDir})
		link, err := agentlink.ServeLocal(service, access, log.Printf)
		if err != nil {
			t.Fatal(err)
		}
		dill.crash = sync.OnceFunc(link.Close)
		t.Cleanup(dill.crash)
		s.EnableLocalAgent(link.Client())
	}
	start()

	owner := (&classFixture{authn: s.authn}).signIn(t, "admin", "fixture-only-password")
	var said strings.Builder
	do := func(method, path string, form url.Values) string {
		t.Helper()
		r := fixtureRequest(method, path, form.Encode())
		r.AddCookie(owner.cookie)
		r.Header.Set("X-CSRF-Token", owner.csrf)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		fmt.Fprintln(&said, method, path, w.Code, w.Header(), w.Body.String())
		return w.Body.String()
	}
	expect := func(what, body, want string) {
		t.Helper()
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q: %s", what, want, body)
		}
	}
	apply := func() {
		t.Helper()
		review := do("POST", "/web/stacks/example/host/plan", url.Values{})
		expect("the review", review, "with the saved login for "+registry)
		id := regexp.MustCompile(`data-request="([^"]+)"`).FindStringSubmatch(review)
		if id == nil {
			t.Fatal("no review: ", review)
		}
		do("POST", "/web/stacks/example/host/apply", url.Values{"request": {id[1]}, "take_over": {"on"}})
		do("GET", "/web/stacks/example/host/status?request="+id[1], nil)
	}

	do("POST", "/settings/registries", url.Values{"registry": {registry}, "username": {loginUser}, "password": {loginPassword}, "all_hosts": {"on"}})
	do("POST", "/settings/registries", url.Values{"registry": {"https://not/an/address"}, "username": {loginUser}, "password": {loginPassword}, "all_hosts": {"on"}})
	test := url.Values{"registry": {registry}, "host": {"local"}}
	update := func() string { return do("POST", "/web/stacks/example/host/update-pull", url.Values{}) }
	check := func() string { return do("POST", "/api/stacks/example/updates", nil) }

	expect("the test", do("POST", "/settings/registries/test", test), "Works")
	apply()
	expect("the update", update(), "with the saved login for "+registry)
	expect("the check", check(), `"current"`)

	registryMode.Store("refused")
	dill.mode.Store("refused")
	eng.RefusePulls(true)
	expect("the refused test", do("POST", "/settings/registries/test", test), "Refused")
	expect("the refused update", update(), registry+" refused the saved login")
	expect("the refused check", check(), "refused the saved login")
	apply()

	registryMode.Store("redirect")
	expect("the redirected test", do("POST", "/settings/registries/test", test), "Could not ask")
	check()
	registryMode.Store("unsafe")
	const unsafe = "was not sent: its token service uses http"
	expect("the unsafe test", do("POST", "/settings/registries/test", test), unsafe)
	expect("the unsafe update", update(), "The login for "+registry+" "+unsafe)
	do("POST", "/settings/registries", url.Values{"registry": {registry}, "username": {loginUser}, "password": {loginPassword}, "all_hosts": {"on"}})
	expect("the unsafe check", check(), unsafe)
	if elsewhere.Load() != 0 {
		t.Error("the login went to another host")
	}

	dill.mode.Store("crash")
	apply()
	start() // the agent is back, and is asked what became of it
	for _, path := range []string{"/settings/registries", "/stacks/example", "/web/stacks/example/host/history", "/settings/audit", "/settings/audit/export", "/activity", "/settings/webhooks", "/api/stacks/example/updates"} {
		do("GET", path, nil)
	}

	dill.mu.Lock()
	defer dill.mu.Unlock()
	if len(dill.logins) != 3 {
		t.Errorf("%d applies", len(dill.logins))
	}
	for _, sent := range dill.logins {
		if len(sent) != 1 || sent[0].Registry != registry || sent[0].Username != loginUser || sent[0].Password != loginPassword {
			t.Error("an apply had other logins")
		}
	}
	if pulls := eng.CredentialPulls(); len(pulls) != 1 || pulls[0].Password != loginPassword {
		t.Errorf("%d pulls with a login", len(pulls))
	}

	basic := loginUser + ":" + loginPassword
	secrets := []string{loginUser, loginPassword, "recognisable-7c21", url.QueryEscape(loginPassword), base64.StdEncoding.EncodeToString([]byte(basic)), base64.URLEncoding.EncodeToString([]byte(basic))}
	clean := func(where, text string) {
		t.Helper()
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the login", where)
			}
		}
	}
	clean("an answer", said.String())
	clean("the log", logged.String())
	kept := false
	err := filepath.WalkDir(s.cfg.DataDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if filepath.Base(path) == registrylogin.File {
			kept = bytes.Contains(data, []byte("recognisable-7c21"))
			return err
		}
		clean(path, string(data))
		return err
	})
	if err != nil || !kept {
		t.Error("the search found no saved login, so it proves nothing: ", err)
	}
	audit, err := os.ReadFile(s.audit.Path())
	for _, action := range []string{"registry.login.save", "registry.login.test"} {
		if err != nil || !strings.Contains(string(audit), action) {
			t.Error("not audited: ", action, err)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// Only the owner's browser session, with a CSRF token, adds, tries or removes a
// login. The route table refuses other roles; see TestRouteClasses.
func TestRegistryLoginsAreTheOwnersSessionOnly(t *testing.T) {
	s, _, _, _ := dispatcherServer(t)
	owner := (&classFixture{authn: s.authn}).signIn(t, "admin", "fixture-only-password")
	send := func(path string, form url.Values, change func(*http.Request)) *httptest.ResponseRecorder {
		r := fixtureRequest(http.MethodPost, path, form.Encode())
		change(r)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	session := func(r *http.Request) { r.AddCookie(owner.cookie); r.Header.Set("X-CSRF-Token", owner.csrf) }
	file := filepath.Join(s.cfg.DataDir, registrylogin.File)
	form := func() url.Values {
		return url.Values{"registry": {"GHCR.io"}, "username": {loginUser}, "password": {loginPassword}, "all_hosts": {"on"}, "host": {"local"}}
	}
	denied := map[string]func(*http.Request){
		"signed out": func(*http.Request) {},
		"no CSRF":    func(r *http.Request) { r.AddCookie(owner.cookie) },
		"API token":  func(r *http.Request) { r.Header.Set("Authorization", "Bearer fixture-token") },
	}
	refuse := func() {
		t.Helper()
		before, _ := os.ReadFile(file)
		for name, change := range denied {
			for _, path := range []string{"/settings/registries", "/settings/registries/delete", "/settings/registries/test"} {
				if w := send(path, form(), change); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized && w.Code != http.StatusFound {
					t.Errorf("%s %s: %d", name, path, w.Code)
				}
			}
		}
		if after, _ := os.ReadFile(file); !bytes.Equal(before, after) {
			t.Error("a refused request changed the logins")
		}
	}
	refuse()
	unknown := form()
	unknown.Del("all_hosts")
	unknown.Set("host", "no-such-host")
	if w := send("/settings/registries", unknown, session); w.Code != http.StatusBadRequest {
		t.Error("a login for an unknown host: ", w.Code)
	}
	if w := send("/settings/registries", form(), session); w.Header().Get("HX-Redirect") != "/settings/registries" {
		t.Fatal(w.Code, w.Body.String())
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info, err)
	}
	refuse()
	send("/settings/registries/delete", url.Values{"registry": {"ghcr.io"}}, session)
	if data, err := os.ReadFile(file); err != nil || strings.Contains(string(data), "ghcr.io") {
		t.Error("not removed: ", err)
	}
}
