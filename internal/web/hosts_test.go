package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/testutil"
)

const hostsToken = "synthetic-hosts-token"

type hostsRig struct {
	t       *testing.T
	handler *Handler
	router  http.Handler
	lab     *hosttest.Lab
}

func newHostsRig(t *testing.T, enable bool, version ...string) *hostsRig {
	t.Helper()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password", APIToken: hostsToken})
	h := newHandler(t, Deps{Auth: authn})
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	router.Post("/login", authn.HandleLogin)
	h.Timeouts = httpx.Timeouts{Default: 5 * time.Second}
	h.Mount(router)
	lab, err := hosttest.NewLab(t.TempDir(), version...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	rig := &hostsRig{t: t, handler: h, router: router, lab: lab}
	if enable {
		h.fleet = h.hosts.newHostsAccess(lab.Manager(), lab.Manager())
	}
	return rig
}

func (r *hostsRig) do(method, path string, header map[string]string, form url.Values) *httptest.ResponseRecorder {
	r.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.router.ServeHTTP(w, req)
	return w
}

func hostsBearer() map[string]string {
	return map[string]string{"Authorization": "Bearer " + hostsToken}
}

// session signs in as the owner and returns headers for a browser session.
func (r *hostsRig) session() map[string]string {
	r.t.Helper()
	w := r.do("POST", "/login", nil, url.Values{"user": {"admin"}, "password": {"synthetic-password"}})
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		r.t.Fatalf("login failed: %d", w.Code)
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	// Not /hosts, which may list this machine's containers.
	page := r.do("GET", "/settings", map[string]string{"Cookie": cookie}, nil)
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(m) != 2 {
		r.t.Fatalf("no CSRF token on /settings (%d)", page.Code)
	}
	return map[string]string{"Cookie": cookie, "X-CSRF-Token": m[1]}
}

func service(access func(int) *string, metrics bool) *hosttest.Service {
	d := &agentapi.DescribeResponse{
		AgentVersion: "1.2.3", DillVersion: "0.25.0",
		Host:   &agentapi.HostInfo{OperatingSystem: "Debian 13", CpuCount: new(uint32(8)), MemoryTotalBytes: new(uint64(32 << 30))},
		Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Version: "27.4", Id: "eng-1"},
	}
	s := &hosttest.Service{Description: d}
	if metrics {
		s.Every = 20 * time.Millisecond
		s.Sample = func(n int) *agentapi.StreamHostMetricsResponse {
			m := &agentapi.StreamHostMetricsResponse{
				MemoryTotalBytes: new(uint64(32 << 30)), MemoryAvailableBytes: new(uint64(8 << 30)), LoadPerCore: new(0.5),
				EngineId: access(n),
			}
			if n > 0 {
				m.CpuUsedRatio = new(0.25)
			}
			if m.EngineId != nil {
				m.EngineDisk = &agentapi.DiskUsage{TotalBytes: 100 << 30, AvailableBytes: 40 << 30}
			}
			return m
		}
	}
	return s
}

func engineID(id string) func(int) *string { return func(int) *string { return new(id) } }

// Without paired hosts the list still shows this machine and says why none can
// be paired; no paired host's page answers.
func TestHostsWithoutPairing(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	for _, p := range []string{"/hosts/abc", "/web/hosts/stream?host=abc&interval=5"} {
		if w := rig.do("GET", p, hostsBearer(), nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s with hosts off: %d", p, w.Code)
		}
	}
	body := rig.do("GET", "/hosts", hostsBearer(), nil).Body.String()
	for _, want := range []string{`data-host="local"`, "Cannot add a host", `data-nav="hosts"`} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if strings.Contains(body, "data-host-open") {
		t.Error("Add host is offered while pairing is off")
	}
	if w := rig.do("GET", "/web/palette", hostsBearer(), nil); !strings.Contains(w.Body.String(), `"label":"Hosts"`) {
		t.Errorf("palette has no Hosts: %s", w.Body)
	}
	rig.handler.fleet = nil
	if rig.handler.fleet != nil {
		t.Error("hosts turned on without a pairing service")
	}
}

// A Brine that cannot pair says what to change, offers no command and creates
// none. A loopback address is mentioned only while nothing is paired.
func TestHostsSayWhatPairingNeeds(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	session := rig.session()
	rig.handler.LoopbackOnly = true
	body := rig.do("GET", "/hosts", map[string]string{"Cookie": session["Cookie"]}, nil).Body.String()
	if !strings.Contains(body, "listens only on this computer") || !strings.Contains(body, "data-host-open") {
		t.Fatalf("loopback: %s", body)
	}
	const reason = "Set --agent-image."
	rig.handler.PairingOff = reason
	body = rig.do("GET", "/hosts", map[string]string{"Cookie": session["Cookie"]}, nil).Body.String()
	if !strings.Contains(body, reason) || strings.Contains(body, "data-host-open") || strings.Contains(body, "listens only on this computer") {
		t.Fatalf("pairing off: %s", body)
	}
	form := url.Values{"name": {"media"}, "access": {"read-only"}, "engine": {"docker"}, "brine_url": {"https://brine.example.com"}}
	if w := rig.do("POST", "/hosts/join", session, form); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), reason) || strings.Contains(w.Body.String(), "command") {
		t.Fatalf("join: %d %s", w.Code, w.Body.String())
	}
	if w := rig.do("POST", "/hosts/join", hostsBearer(), form); w.Code != http.StatusForbidden {
		t.Fatalf("join with a token: %d", w.Code)
	}
}

func TestHostsPagesShowEveryState(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	// Seen once, then Brine restarts and the host does not come back.
	unseen, err := rig.lab.Pair("unseen", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), false))
	if err != nil {
		t.Fatal(err)
	}
	unseen.Stop()
	testutil.OK(t, rig.lab.Restart())
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(rig.lab.Manager(), rig.lab.Manager())

	live, err := rig.lab.Pair("live", agentapi.Access_ACCESS_DEPLOY, service(engineID("eng-1"), true))
	if err != nil {
		t.Fatal(err)
	}
	_ = live
	if _, err := rig.lab.Pair("quiet", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), false)); err != nil {
		t.Fatal(err)
	}
	noEngine := service(engineID("eng-1"), true)
	noEngine.Description.Engine = nil
	if _, err := rig.lab.Pair("no-engine", agentapi.Access_ACCESS_READ_ONLY, noEngine); err != nil {
		t.Fatal(err)
	}
	oldEngine := service(engineID("eng-1"), true)
	oldEngine.Description.Engine = &agentapi.EngineInfo{Refused: "Docker 25.0.5 (API 1.44) is too old"}
	if _, err := rig.lab.Pair("old-engine", agentapi.Access_ACCESS_READ_ONLY, oldEngine); err != nil {
		t.Fatal(err)
	}
	gone, err := rig.lab.Pair("gone", agentapi.Access_ACCESS_DEPLOY, service(engineID("eng-1"), true))
	if err != nil {
		t.Fatal(err)
	}
	gone.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		connected := 0
		for _, h := range rig.lab.Manager().List() {
			if h.Connected {
				connected++
			}
		}
		if connected == 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	testutil.Unlisted(t, rig.handler.Stacks)
	rows := map[string]string{}
	list := rig.do("GET", "/hosts", hostsBearer(), nil)
	if list.Code != http.StatusOK || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %d %v", list.Code, list.Header())
	}
	for _, row := range regexp.MustCompile(`(?s)<li class="ui-lines-row ui-line" id="host-.*?</li>`).FindAllString(list.Body.String(), -1) {
		name := regexp.MustCompile(`<bdi>([^<]+)</bdi>`).FindStringSubmatch(row)[1]
		rows[name] = row
	}
	if len(rows) != 7 || !strings.Contains(rows["local"], `data-host="local"`) {
		t.Fatalf("rows: %v", rows)
	}
	want := map[string][]string{
		"live":       {`ui-mark-ok`, `aria-label="Connected"`, `data-host-metrics="live"`, `data-joined="20`, `data-spark="cpu"`, `data-fig="disk"`, "Docker 27.4"},
		"quiet":      {`ui-mark-ok`, "<dt>Access</dt><dd>read-only</dd>"},
		"no-engine":  {`ui-mark-wrong`, ">engine unavailable<", "cannot reach its container engine"},
		"old-engine": {`ui-mark-wrong`, "engine unavailable", "Docker 25.0.5 (API 1.44) is too old."},
		"gone":       {`ui-mark-unknown`, ">not connected, ", "Its details are what it last reported.", "Docker 27.4"},
		"unseen":     {`ui-mark-unknown`, ">not connected<", "not seen since Brine started", "<dt>Stacks</dt><dd>unknown</dd>"},
	}
	for name, parts := range want {
		for _, part := range parts {
			if !strings.Contains(rows[name], part) {
				t.Errorf("%s row lacks %q:\n%s", name, part, rows[name])
			}
		}
	}
	// The states do not look alike.
	if strings.Contains(rows["gone"], "not seen since Brine started") {
		t.Error("states are mixed up")
	}
	if strings.Contains(rows["unseen"], "<dt>Engine") || strings.Contains(rows["unseen"], "data-fig") {
		t.Error("a host that was never described shows an engine or figures")
	}

	for _, h := range rig.lab.Manager().List() {
		page := rig.do("GET", "/hosts/"+h.ID, hostsBearer(), nil)
		body := page.Body.String()
		if page.Code != http.StatusOK {
			t.Fatalf("%s: %d", h.Name, page.Code)
		}
		switch h.Name {
		case "live":
			for _, part := range []string{`data-chart="cpu"`, `data-chart="mem"`, `data-chart="disk"`, `data-chart="load"`, "Load per core", "Docker 27.4", "Debian 13, 8 CPUs, 32 GiB", "1.2.3, dill 0.25.0", "<dd>deploy</dd>", `data-range="1h" disabled`, `Switch on <a href="/settings/metrics-history">Metrics history</a>`} {
				if !strings.Contains(body, part) {
					t.Errorf("live detail lacks %q", part)
				}
			}
			if strings.Contains(body, "Stacks on") {
				t.Error("the page lists stacks, which Brine cannot attribute to a host yet")
			}
		case "gone":
			for _, part := range []string{`data-host-state="not connected"`, "what it last reported"} {
				if !strings.Contains(body, part) {
					t.Errorf("disconnected detail lacks %q", part)
				}
			}
		case "unseen":
			if !strings.Contains(body, "not seen since Brine started") || !strings.Contains(body, "<dt>Added</dt>") || strings.Contains(body, "<dt>Access</dt>") || strings.Contains(body, ">—<") {
				t.Error("unseen detail wrong")
			}
		case "no-engine":
			if !strings.Contains(body, `data-host-state="engine unavailable"`) {
				t.Error("no-engine detail lacks the state")
			}
		}
	}
	if w := rig.do("GET", "/hosts/doesnotexist", hostsBearer(), nil); w.Code != http.StatusNotFound {
		t.Errorf("missing host: %d", w.Code)
	}
}

type sseEvent struct {
	Kind string
	Data map[string]any
}

func readEvents(t *testing.T, resp *http.Response, stop func(sseEvent) bool) []sseEvent {
	t.Helper()
	var out []sseEvent
	scan := bufio.NewScanner(resp.Body)
	var kind string
	timeout := time.AfterFunc(10*time.Second, func() { resp.Body.Close() })
	defer timeout.Stop()
	for scan.Scan() {
		line := scan.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev := sseEvent{Kind: kind, Data: map[string]any{}}
			testutil.OK(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.Data))
			out = append(out, ev)
			if stop(ev) {
				return out
			}
		}
	}
	return out
}

func (r *hostsRig) stream(query string) *http.Response {
	r.t.Helper()
	srv := httptest.NewServer(r.router)
	r.t.Cleanup(srv.Close)
	req, _ := http.NewRequest("GET", srv.URL+"/web/hosts/stream?"+query, nil)
	req.Header.Set("Authorization", "Bearer "+hostsToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestHostStreamSamplesAndStates(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	swap := service(func(n int) *string {
		if n < 3 {
			return new("eng-1")
		}
		return new("eng-2")
	}, true)
	quiet := service(func(n int) *string {
		if n < 2 {
			return new("eng-1")
		}
		return nil
	}, true)
	for name, svc := range map[string]*hosttest.Service{"swap": swap, "quiet": quiet} {
		if _, err := rig.lab.Pair(name, agentapi.Access_ACCESS_READ_ONLY, svc); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	for _, h := range rig.lab.Manager().List() {
		ids[h.Name] = h.ID
	}

	// Samples carry what the host reported, unset values stay unset, and a
	// different engine is flagged once.
	resp := rig.stream("host=" + ids["swap"] + "&interval=5")
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %v", resp.Header)
	}
	samples := 0
	got := readEvents(t, resp, func(e sseEvent) bool {
		if e.Kind == "sample" {
			samples++
		}
		return samples >= 6
	})
	changed := 0
	for i, e := range got {
		if e.Kind != "sample" {
			continue
		}
		if i == 1 { // the first sample after "streaming"
			if _, has := e.Data["cpu"]; has {
				t.Errorf("first sample has a CPU value: %v", e.Data)
			}
		}
		if e.Data["engine_changed"] == true {
			changed++
		}
		if e.Data["engine_set"] != true {
			t.Errorf("sample without engine: %v", e.Data)
		}
	}
	if changed != 1 {
		t.Errorf("engine_changed flagged %d times", changed)
	}

	// A sample without an engine has no disk reading and does not reset anything.
	resp = rig.stream("host=" + ids["quiet"] + "&interval=5")
	var bare sseEvent
	readEvents(t, resp, func(e sseEvent) bool {
		if e.Kind == "sample" && e.Data["engine_set"] != true {
			bare = e
			return true
		}
		return false
	})
	if bare.Data == nil || bare.Data["disk_total"] != nil || bare.Data["engine_changed"] == true {
		t.Errorf("bare sample: %v", bare.Data)
	}

	// Hosts that cannot stream say why, without opening anything.
	resp = rig.stream("host=missing&interval=5")
	states := map[string]string{}
	readEvents(t, resp, func(e sseEvent) bool {
		states[e.Data["host"].(string)] = e.Data["state"].(string)
		return len(states) == 1
	})
	if states["missing"] != "gone" {
		t.Errorf("states: %v", states)
	}

	// One-off refresh ends by itself after two samples.
	resp = rig.stream("host=" + ids["swap"] + "&once=1")
	events := readEvents(t, resp, func(e sseEvent) bool { return e.Data["state"] == "done" })
	n := 0
	for _, e := range events {
		if e.Kind == "sample" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("once gave %d samples", n)
	}
}

func TestHostStreamRefusesBadRequests(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	for _, q := range []string{"", "host=a", "host=a&interval=7", "host=a&interval=0"} {
		if w := rig.do("GET", "/web/hosts/stream?"+q, hostsBearer(), nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", q, w.Code)
		}
	}
	many := url.Values{"interval": {"5"}}
	for i := range maxStreamHosts + 1 {
		many.Add("host", "h"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if w := rig.do("GET", "/web/hosts/stream?"+many.Encode(), hostsBearer(), nil); w.Code != http.StatusBadRequest {
		t.Errorf("%d hosts: %d", maxStreamHosts+1, w.Code)
	}
	if w := rig.do("GET", "/web/hosts/stream?host=a&interval=5", nil, nil); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Errorf("anonymous: %d", w.Code)
	}
}

// fakePairing records what the page asks for and can fail.
type fakePairing struct {
	req     hosts.JoinRequest
	err     error
	revoked []string
	renamed []string
	upgrade []string
}

func (f *fakePairing) UpgradeAgent(id string) error {
	f.upgrade = append(f.upgrade, id)
	return f.err
}

func (f *fakePairing) CreateJoin(_ context.Context, r hosts.JoinRequest) (hosts.Join, error) {
	f.req = r
	if f.err != nil {
		return hosts.Join{}, f.err
	}
	return hosts.Join{Command: "BRINE_JOIN=synthetic-secret-code docker run example", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(15 * time.Minute)}, nil
}

func (f *fakePairing) Rename(_ context.Context, id, name string) error {
	f.renamed = append(f.renamed, id+" "+name)
	return f.err
}

func (f *fakePairing) Revoke(_ context.Context, id string) error {
	f.revoked = append(f.revoked, id)
	return f.err
}

func TestJoinNeedsTheOwnersBrowserSession(t *testing.T) {
	rig := newHostsRig(t, true)
	fake := &fakePairing{}
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(rig.lab.Manager(), fake)
	form := url.Values{"name": {"media"}, "access": {"read-only"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}}

	if w := rig.do("POST", "/hosts/join", nil, form); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
	session := rig.session()
	noCSRF := map[string]string{"Cookie": session["Cookie"]}
	if w := rig.do("POST", "/hosts/join", noCSRF, form); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	if w := rig.do("POST", "/hosts/join", hostsBearer(), form); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "BRINE_JOIN") {
		t.Errorf("API token: %d %s", w.Code, w.Body)
	}
	if w := rig.do("POST", "/hosts/x/revoke", hostsBearer(), url.Values{"confirm": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("API token revoke: %d", w.Code)
	}
	if fake.req.Name != "" || len(fake.revoked) != 0 {
		t.Fatalf("a refused request reached the pairing service: %+v", fake)
	}

	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(io.Discard)
	w := rig.do("POST", "/hosts/join", session, form)
	if w.Code != http.StatusOK {
		t.Fatalf("join: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Location") != "" {
		t.Errorf("headers: %v", w.Header())
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !strings.HasPrefix(body["command"], "BRINE_JOIN=") || body["created_at"] == "" || body["expires_at"] == "" || body["name"] != "media" {
		t.Fatalf("body: %s", w.Body)
	}
	if fake.req.Access != agentapi.Access_ACCESS_READ_ONLY || fake.req.Engine != agentapi.EngineKind_ENGINE_KIND_DOCKER || fake.req.BrineURL != "https://brine.example.test" || fake.req.Name != "media" {
		t.Errorf("request: %+v", fake.req)
	}
	// The command is in this response and nowhere else.
	if strings.Contains(logs.String(), "synthetic-secret-code") {
		t.Errorf("the command is in the log: %s", logs.String())
	}
	for _, p := range []string{"/hosts", "/web/palette"} {
		if page := rig.do("GET", p, session, nil); strings.Contains(page.Body.String(), "synthetic-secret-code") {
			t.Errorf("%s shows the command", p)
		}
	}

	// Input the service rejects is shown; anything else is not.
	fake.err = hosts.InvalidJoinError("Give the host a name of up to 64 characters.")
	if w := rig.do("POST", "/hosts/join", session, form); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Give the host a name") {
		t.Errorf("invalid: %d %s", w.Code, w.Body)
	}
	fake.err = errors.New("disk exploded at /secret/path")
	w = rig.do("POST", "/hosts/join", session, form)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Couldn't create the command. Try again.") || strings.Contains(w.Body.String(), "secret/path") {
		t.Errorf("failure: %d %s", w.Code, w.Body)
	}
	if strings.Contains(logs.String(), "media") || strings.Contains(logs.String(), "brine.example.test") {
		t.Errorf("the request body is in the log: %s", logs.String())
	}
	// Rootless is Podman run by the user who runs the command.
	fake.err = nil
	form.Set("engine", "podman-rootless")
	if w := rig.do("POST", "/hosts/join", session, form); w.Code != http.StatusOK || fake.req.Engine != agentapi.EngineKind_ENGINE_KIND_PODMAN || !fake.req.Rootless {
		t.Errorf("rootless: %d %+v", w.Code, fake.req)
	}
	for _, bad := range []url.Values{
		{"name": {"a"}, "access": {"root"}, "engine": {"docker"}},
		{"name": {"a"}, "access": {"deploy"}, "engine": {"lxc"}},
	} {
		if w := rig.do("POST", "/hosts/join", session, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
}

func TestRevokeNeedsTheTypedName(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	if _, err := rig.lab.Pair("media", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), false)); err != nil {
		t.Fatal(err)
	}
	id := rig.lab.Manager().List()[0].ID
	session := rig.session()
	if w := rig.do("POST", "/hosts/"+id+"/revoke", map[string]string{"Cookie": session["Cookie"]}, url.Values{"confirm": {"media"}}); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	for _, typed := range []string{"", "Media", "media "} {
		if w := rig.do("POST", "/hosts/"+id+"/revoke", session, url.Values{"confirm": {typed}}); w.Code != http.StatusBadRequest {
			t.Errorf("typed %q: %d", typed, w.Code)
		}
	}
	if len(rig.lab.Manager().List()) != 1 {
		t.Fatal("the host went without confirmation")
	}
	w := rig.do("POST", "/hosts/"+id+"/revoke", session, url.Values{"confirm": {"media"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"redirect":"/hosts"`) {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if len(rig.lab.Manager().List()) != 0 {
		t.Error("the host is still paired")
	}
	if w := rig.do("POST", "/hosts/"+id+"/revoke", session, url.Values{"confirm": {"media"}}); w.Code != http.StatusNotFound {
		t.Errorf("again: %d", w.Code)
	}
}

func TestJoinThroughTheRealManagerWaitsForTheHost(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	session := rig.session()
	form := url.Values{"name": {"new-box"}, "access": {"deploy"}, "engine": {"podman"}, "brine_url": {"https://brine.example.test"}}
	w := rig.do("POST", "/hosts/join", session, form)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "podman run") {
		t.Fatalf("join: %d", w.Code)
	}
	// A command that has not been run is not a host.
	if len(rig.lab.Manager().List()) != 0 {
		t.Error("a host was listed before its command ran")
	}
	if page := rig.do("GET", "/hosts", session, nil); !strings.Contains(page.Body.String(), `data-host="local"`) {
		t.Error("empty list not explained")
	}
	bad := url.Values{"name": {strings.Repeat("x", 65)}, "access": {"deploy"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}}
	if w := rig.do("POST", "/hosts/join", session, bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "up to 64 letters") {
		t.Errorf("bad name: %d %s", w.Code, w.Body)
	}
}

func TestJoinCommandAllowsConsolesOnlyWhereTheyCanRun(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	session := rig.session()
	form := func(access, engine string, console bool) url.Values {
		v := url.Values{"name": {"box"}, "access": {access}, "engine": {engine}, "brine_url": {"https://brine.example.test"}}
		if console {
			v.Set("console", "1")
		}
		return v
	}
	if w := rig.do("POST", "/hosts/join", session, form("deploy", "docker", true)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "agent --self-upgrade --allow-console") {
		t.Fatalf("allowed: %d %s", w.Code, w.Body)
	}
	if w := rig.do("POST", "/hosts/join", session, form("deploy", "docker", false)); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "allow-console") {
		t.Fatalf("not asked for: %d", w.Code)
	}
	for _, engine := range []string{"podman", "podman-rootless"} {
		if w := rig.do("POST", "/hosts/join", session, form("deploy", engine, true)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "--allow-console") {
			t.Errorf("%s: %d %s", engine, w.Code, w.Body)
		}
	}
	if w := rig.do("POST", "/hosts/join", session, form("read-only", "docker", true)); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "allow-console") {
		t.Errorf("read-only: %d %s", w.Code, w.Body)
	}
}

func TestBuildHostViewUnknownValuesAreNotZero(t *testing.T) {
	t.Parallel()
	v := buildHostView(hosts.Host{ID: "a", Name: "x", Connected: true, Description: &agentapi.DescribeResponse{
		Host: &agentapi.HostInfo{OperatingSystem: "Debian"}, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_PODMAN},
	}})
	if v.System != "Debian" || v.Access != "" || v.Agent != "" {
		t.Errorf("unset values became known: %+v", v)
	}
	if v.Engine != "Podman" || v.Metrics != "live" {
		t.Errorf("view: %+v", v)
	}
}

// A host on the engine Brine itself uses shows why it was refused, connected
// or not, and a host being checked says it is not used yet.
func TestBuildHostViewRefusedAndChecking(t *testing.T) {
	t.Parallel()
	described := &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}}
	for _, connected := range []bool{true, false} {
		v := buildHostView(hosts.Host{ID: "a", Name: "mirror", Connected: connected, Description: described, Refused: "synthetic reason", RefusedNote: "On the engine Brine itself uses"})
		if v.Words != "refused" || v.Level != levelWrong || v.Refused != "synthetic reason" || !strings.Contains(v.Why, "synthetic reason") || v.Metrics != "none" {
			t.Errorf("refused, connected %v: %+v", connected, v)
		}
	}
	// An agent of another version says so in the list, and its reason and command are kept.
	old := buildHostView(hosts.Host{ID: "a", Name: "edge", Connected: false, Description: described, Refused: "upgrade the agent", RefusedNote: "Agent 0.1.0, Brine 0.2.0", Upgrade: "the command"})
	if old.Words != "refused" || !strings.Contains(old.Why, "upgrade the agent") || old.Upgrade != "the command" {
		t.Errorf("old agent: %+v", old)
	}
	v := buildHostView(hosts.Host{ID: "a", Name: "twin", Connected: true, Description: described, Checking: true})
	if v.Words != "not used yet" || v.Level != levelUnknown || !strings.Contains(v.Why, "not used until Brine can tell") {
		t.Errorf("checking: %+v", v)
	}
}

// Revoking names the stacks still bound to the host before it is confirmed.
func TestRevokeDialogNamesBoundStacks(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	const id = "h1"
	page := func() string {
		w := r.do("GET", "/hosts/"+id, r.session, nil)
		if w.Code != 200 {
			t.Fatalf("page: %d", w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(page(), "data-revoke-stacks") {
		t.Fatal("a host with no stacks names some")
	}
	testutil.OK(t, r.store.SetHost("web", id))
	if body := page(); !strings.Contains(body, "still bound to edge") || !strings.Contains(body, "<bdi>web</bdi>") {
		t.Fatalf("the bound stack is not named: %s", body)
	}
}
