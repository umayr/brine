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
	"github.com/umayr/brine/internal/oldtargets"
	"github.com/umayr/brine/internal/store"
)

const hostsToken = "synthetic-hosts-token"

type hostsRig struct {
	t       *testing.T
	handler *Handler
	router  http.Handler
	lab     *hosttest.Lab
}

func newHostsRig(t *testing.T, enable bool) *hostsRig {
	t.Helper()
	authn, err := auth.New(auth.Config{User: "admin", Password: "synthetic-password", APIToken: hostsToken})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{auth: authn}
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	router.Post("/login", authn.HandleLogin)
	Mount(router, h, httpx.Timeouts{Default: 5 * time.Second})
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	rig := &hostsRig{t: t, handler: h, router: router, lab: lab}
	if enable {
		h.EnableHosts(lab.Manager(), lab.Manager())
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
	page := r.do("GET", "/hosts", map[string]string{"Cookie": cookie}, nil)
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(m) != 2 {
		r.t.Fatalf("no CSRF token on /hosts (%d)", page.Code)
	}
	return map[string]string{"Cookie": cookie, "X-CSRF-Token": m[1]}
}

func service(access func(int) *string, metrics bool) *hosttest.Service {
	d := &agentapi.DescribeResponse{
		AgentVersion: "1.2.3", DillVersion: "0.25.0",
		Host:   &agentapi.HostInfo{OperatingSystem: "Debian 13", CpuCount: hu32(8), MemoryTotalBytes: hu64(32 << 30)},
		Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Version: "27.4", Id: "eng-1"},
	}
	if metrics {
		d.Features = []agentapi.Feature{agentapi.Feature_FEATURE_HOST_METRICS}
	}
	s := &hosttest.Service{Description: d}
	if metrics {
		s.Every = 20 * time.Millisecond
		s.Sample = func(n int) *agentapi.StreamHostMetricsResponse {
			m := &agentapi.StreamHostMetricsResponse{
				MemoryTotalBytes: hu64(32 << 30), MemoryAvailableBytes: hu64(8 << 30), LoadPerCore: hf64(0.5),
				EngineId: access(n),
			}
			if n > 0 {
				m.CpuUsedRatio = hf64(0.25)
			}
			if m.EngineId != nil {
				m.EngineDisk = &agentapi.DiskUsage{TotalBytes: 100 << 30, AvailableBytes: 40 << 30}
			}
			return m
		}
	}
	return s
}

func hu32(v uint32) *uint32   { return &v }
func hu64(v uint64) *uint64   { return &v }
func hf64(v float64) *float64 { return &v }
func hsp(v string) *string    { return &v }

func engineID(id string) func(int) *string { return func(int) *string { return hsp(id) } }

func TestHostsAreOffUntilEnabled(t *testing.T) {
	rig := newHostsRig(t, false)
	for _, p := range []string{"/hosts", "/hosts/abc", "/web/hosts/stream?host=abc&interval=5"} {
		if w := rig.do("GET", p, hostsBearer(), nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s with hosts off: %d", p, w.Code)
		}
	}
	if w := rig.do("GET", "/settings", hostsBearer(), nil); strings.Contains(w.Body.String(), `data-nav="hosts"`) {
		t.Error("the navigation names Hosts while hosts are off")
	}
	rig.handler.EnableHosts(rig.lab.Manager(), nil)
	if rig.handler.hostsOn() {
		t.Error("hosts turned on without a pairing service")
	}
	rig.handler.EnableHosts(rig.lab.Manager(), rig.lab.Manager())
	if w := rig.do("GET", "/settings", hostsBearer(), nil); !strings.Contains(w.Body.String(), `data-nav="hosts"`) || !strings.Contains(w.Body.String(), `href="/hosts"`) {
		t.Error("the navigation has no Hosts entry while hosts are on")
	}
	if w := rig.do("GET", "/web/palette", hostsBearer(), nil); !strings.Contains(w.Body.String(), `"label":"Hosts"`) {
		t.Errorf("palette has no Hosts: %s", w.Body)
	}
}

func TestHostsPagesShowEveryState(t *testing.T) {
	rig := newHostsRig(t, true)
	// Seen once, then Brine restarts and the host does not come back.
	unseen, err := rig.lab.Pair("unseen", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), false))
	if err != nil {
		t.Fatal(err)
	}
	unseen.Stop()
	if err := rig.lab.Restart(); err != nil {
		t.Fatal(err)
	}
	rig.handler.EnableHosts(rig.lab.Manager(), rig.lab.Manager())

	live, err := rig.lab.Pair("live", agentapi.Access_ACCESS_DEPLOY, service(engineID("eng-1"), true))
	if err != nil {
		t.Fatal(err)
	}
	_ = live
	if _, err := rig.lab.Pair("metrics-off", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), false)); err != nil {
		t.Fatal(err)
	}
	noEngine := service(engineID("eng-1"), true)
	noEngine.Description.Engine = nil
	if _, err := rig.lab.Pair("no-engine", agentapi.Access_ACCESS_READ_ONLY, noEngine); err != nil {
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
		if connected == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	rows := map[string]string{}
	list := rig.do("GET", "/hosts", hostsBearer(), nil)
	if list.Code != http.StatusOK || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %d %v", list.Code, list.Header())
	}
	for _, row := range regexp.MustCompile(`(?s)<tr class="ui-row".*?</tr>`).FindAllString(list.Body.String(), -1) {
		name := regexp.MustCompile(`<bdi>([^<]+)</bdi>`).FindStringSubmatch(row)[1]
		rows[name] = row
	}
	if len(rows) != 5 {
		t.Fatalf("rows: %v", rows)
	}
	want := map[string][]string{
		"live":        {`ui-badge-ok`, "Connected", `data-host-metrics="live"`, `data-joined="20`, `data-spark="cpu"`, `data-live="disk"`, "Deploy", "Docker 27.4"},
		"metrics-off": {`ui-badge-ok`, `data-host-metrics="off"`, ">off<", "Read-only", "does not report metrics"},
		"no-engine":   {`ui-badge-err`, "Engine unavailable", "Unavailable", "cannot reach its container engine"},
		"gone":        {`ui-badge-unknown`, "Disconnected", "last known", "Docker 27.4", "Deploy"},
		"unseen":      {`ui-badge-unknown`, "Disconnected", "Not seen since Brine started", "Paired", ">Unknown<"},
	}
	for name, parts := range want {
		for _, part := range parts {
			if !strings.Contains(rows[name], part) {
				t.Errorf("%s row lacks %q:\n%s", name, part, rows[name])
			}
		}
	}
	// The states do not look alike.
	if strings.Contains(rows["unseen"], "Never") || strings.Contains(rows["gone"], "Not seen since Brine started") {
		t.Error("states are mixed up")
	}
	if strings.Contains(rows["unseen"], "Docker") {
		t.Error("a host that was never described shows an engine")
	}

	for _, h := range rig.lab.Manager().List() {
		page := rig.do("GET", "/hosts/"+h.ID, hostsBearer(), nil)
		body := page.Body.String()
		if page.Code != http.StatusOK {
			t.Fatalf("%s: %d", h.Name, page.Code)
		}
		switch h.Name {
		case "live":
			for _, part := range []string{`data-chart="cpu"`, `data-chart="mem"`, `data-chart="disk"`, `data-chart="load"`, "Engine data disk", "Load per core", "Docker 27.4", "Debian 13", "8 CPUs", "32 GiB", "1.2.3", "dill 0.25.0", "Deploy enabled", `Live<span class="ui-label-collapse"> · 15 min</span>`, `title="Metrics history is off"`, "start Brine with <code>--metrics-history-enabled</code>"} {
				if !strings.Contains(body, part) {
					t.Errorf("live detail lacks %q", part)
				}
			}
			if strings.Contains(body, "Stacks on") {
				t.Error("the page lists stacks, which Brine cannot attribute to a host yet")
			}
		case "metrics-off":
			if strings.Contains(body, `data-chart=`) || !strings.Contains(body, "Metrics are off on metrics-off") {
				t.Error("metrics-off host shows charts")
			}
		case "gone":
			for _, part := range []string{"No live connection", "last known", "last it reported"} {
				if !strings.Contains(body, part) {
					t.Errorf("disconnected detail lacks %q", part)
				}
			}
		case "unseen":
			if !strings.Contains(body, "Not seen since Brine started") || !strings.Contains(body, "Paired") || !strings.Contains(body, "Access unknown") {
				t.Error("unseen detail wrong")
			}
			if !strings.Contains(body, `title="not reported"`) {
				t.Error("unknown values are not marked as not reported")
			}
		case "no-engine":
			if !strings.Contains(body, "Engine unavailable") {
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
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.Data); err != nil {
				t.Fatal(err)
			}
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
	rig := newHostsRig(t, true)
	swap := service(func(n int) *string {
		if n < 3 {
			return hsp("eng-1")
		}
		return hsp("eng-2")
	}, true)
	quiet := service(func(n int) *string {
		if n < 2 {
			return hsp("eng-1")
		}
		return nil
	}, true)
	for name, svc := range map[string]*hosttest.Service{"swap": swap, "quiet": quiet, "off": service(engineID("eng-1"), false)} {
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
	resp = rig.stream("host=" + ids["off"] + "&host=missing&interval=5")
	states := map[string]string{}
	readEvents(t, resp, func(e sseEvent) bool {
		states[e.Data["host"].(string)] = e.Data["state"].(string)
		return len(states) == 2
	})
	if states[ids["off"]] != "off" || states["missing"] != "gone" {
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
	rig := newHostsRig(t, true)
	for _, q := range []string{"", "host=a", "host=a&interval=7", "host=a&interval=0"} {
		if w := rig.do("GET", "/web/hosts/stream?"+q, hostsBearer(), nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", q, w.Code)
		}
	}
	many := url.Values{"interval": {"5"}}
	for i := 0; i < 65; i++ {
		many.Add("host", "h"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if w := rig.do("GET", "/web/hosts/stream?"+many.Encode(), hostsBearer(), nil); w.Code != http.StatusBadRequest {
		t.Errorf("65 hosts: %d", w.Code)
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
}

func (f *fakePairing) CreateJoin(_ context.Context, r hosts.JoinRequest) (hosts.Join, error) {
	f.req = r
	if f.err != nil {
		return hosts.Join{}, f.err
	}
	return hosts.Join{Command: "BRINE_JOIN=synthetic-secret-code docker run example", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(15 * time.Minute)}, nil
}

func (f *fakePairing) Revoke(_ context.Context, id string) error {
	f.revoked = append(f.revoked, id)
	return f.err
}

func TestJoinNeedsTheOwnersBrowserSession(t *testing.T) {
	rig := newHostsRig(t, true)
	fake := &fakePairing{}
	rig.handler.EnableHosts(rig.lab.Manager(), fake)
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
	fake.err = hosts.ErrInvalidJoin("Give the host a name of up to 64 characters.")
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
	rig := newHostsRig(t, true)
	session := rig.session()
	form := url.Values{"name": {"new box"}, "access": {"deploy"}, "engine": {"podman"}, "brine_url": {"https://brine.example.test"}}
	w := rig.do("POST", "/hosts/join", session, form)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "podman run") {
		t.Fatalf("join: %d", w.Code)
	}
	// A command that has not been run is not a host.
	if len(rig.lab.Manager().List()) != 0 {
		t.Error("a host was listed before its command ran")
	}
	if page := rig.do("GET", "/hosts", session, nil); !strings.Contains(page.Body.String(), "No hosts paired") {
		t.Error("empty list not explained")
	}
	bad := url.Values{"name": {strings.Repeat("x", 65)}, "access": {"deploy"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}}
	if w := rig.do("POST", "/hosts/join", session, bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "up to 64 characters") {
		t.Errorf("bad name: %d %s", w.Code, w.Body)
	}
}

func TestJoinCommandAllowsConsolesOnlyWhereTheyCanRun(t *testing.T) {
	rig := newHostsRig(t, true)
	session := rig.session()
	form := func(access, engine string, console bool) url.Values {
		v := url.Values{"name": {"box"}, "access": {access}, "engine": {engine}, "brine_url": {"https://brine.example.test"}}
		if console {
			v.Set("console", "1")
		}
		return v
	}
	if w := rig.do("POST", "/hosts/join", session, form("deploy", "docker", true)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "agent --allow-console") {
		t.Fatalf("allowed: %d %s", w.Code, w.Body)
	}
	if w := rig.do("POST", "/hosts/join", session, form("deploy", "docker", false)); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "allow-console") {
		t.Fatalf("not asked for: %d", w.Code)
	}
	for _, bad := range []url.Values{form("read-only", "docker", true), form("deploy", "podman", true), form("deploy", "podman-rootless", true)} {
		if w := rig.do("POST", "/hosts/join", session, bad); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "allow-console") {
			t.Errorf("%v: %d %s", bad, w.Code, w.Body)
		}
	}
}

func TestBuildHostViewUnknownValuesAreNotZero(t *testing.T) {
	v := buildHostView(hosts.Host{ID: "a", Name: "x", Connected: true, Description: &agentapi.DescribeResponse{
		Host: &agentapi.HostInfo{OperatingSystem: "Debian"}, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_PODMAN},
	}})
	if v.CPUs.Known || v.Memory.Known || v.AccessKnown || v.AgentVersion.Known {
		t.Errorf("unset values became known: %+v", v)
	}
	if got := string(v.CPUs.Render()); !strings.Contains(got, `title="not reported"`) || strings.Contains(got, "0") {
		t.Errorf("rendered %q", got)
	}
	if v.Engine != "Podman" || v.Access != "Unknown" || v.Metrics != "off" {
		t.Errorf("view: %+v", v)
	}
}

// A host on the engine Brine itself uses shows why it was refused, connected
// or not, and a host being checked says it is not used yet.
func TestBuildHostViewRefusedAndChecking(t *testing.T) {
	described := &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER},
		Features: []agentapi.Feature{agentapi.Feature_FEATURE_HOST_METRICS}}
	for _, connected := range []bool{true, false} {
		v := buildHostView(hosts.Host{ID: "a", Name: "mirror", Connected: connected, Description: described, Refused: "synthetic reason"})
		if v.Label != "Refused" || v.Tone != "err" || v.Reason != "synthetic reason" || v.Note != "On the engine Brine itself uses" || v.Metrics != "none" {
			t.Errorf("refused, connected %v: %+v", connected, v)
		}
	}
	// An agent too old for this Brine says so in the list, and its reason is kept.
	old := buildHostView(hosts.Host{ID: "a", Name: "edge", Connected: false, Description: described, Refused: "upgrade the agent", RefusedNote: "Agent too old for this Brine"})
	if old.Label != "Refused" || old.Note != "Agent too old for this Brine" || old.Reason != "upgrade the agent" {
		t.Errorf("old agent: %+v", old)
	}
	v := buildHostView(hosts.Host{ID: "a", Name: "twin", Connected: true, Description: described, Checking: true})
	if v.Label != "Connected" || v.Tone != "unknown" || !strings.Contains(v.Note, "not used until Brine can tell") {
		t.Errorf("checking: %+v", v)
	}
}

// HTTPS targets an earlier release paired are listed for re-pairing, with
// what is bound to them, even while pairing with the agent is off. Nothing
// about them can be changed here.
func TestHostsListsOldHTTPSTargets(t *testing.T) {
	rig := newHostsRig(t, false)
	rig.handler.EnableRetiredTargets(RetiredTargets{
		Targets:  []oldtargets.Target{{ID: "edge", HTTPS: true}, {ID: "old-ssh"}},
		Requests: []store.ManualDeploymentIntent{{Host: "edge", Stack: "web", Resolved: true}, {Host: "gone", Stack: "api", Resolved: true}},
	})
	w := rig.do("GET", "/hosts", hostsBearer(), nil)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("GET /hosts: %d", w.Code)
	}
	for _, want := range []string{`id="retired-targets"`, "Old HTTPS targets", ">edge</bdi>", ">old-ssh</bdi>", "SSH entry from an older release", ">gone</bdi>", "HTTPS target, not in the old list", "1 recorded request, all resolved", "Re-pair with the new agent", "Pairing is off"} {
		if !strings.Contains(body, want) {
			t.Errorf("Hosts lacks %q", want)
		}
	}
	for _, unwanted := range []string{`id="retired-targets-unreadable"`, "Add host"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Hosts shows %q", unwanted)
		}
	}
	section := body[strings.Index(body, `id="retired-targets"`):]
	section = section[:strings.Index(section, "</section>")]
	if strings.Contains(section, "<form") || strings.Contains(section, "<button") {
		t.Error("the old targets can be acted on")
	}
	if w := rig.do("GET", "/hosts/edge", hostsBearer(), nil); w.Code != http.StatusNotFound {
		t.Errorf("an old target has a host page: %d", w.Code)
	}
	if w := rig.do("GET", "/hosts", nil, nil); w.Code == http.StatusOK {
		t.Error("Hosts served without signing in")
	}
}

func TestHostsSaysWhenTheOldTargetsCannotBeRead(t *testing.T) {
	rig := newHostsRig(t, true)
	rig.handler.EnableRetiredTargets(RetiredTargets{Unreadable: true})
	body := rig.do("GET", "/hosts", hostsBearer(), nil).Body.String()
	if !strings.Contains(body, `id="retired-targets-unreadable"`) || !strings.Contains(body, "Brine could not read the old HTTPS targets list") {
		t.Error("an unreadable list is not reported")
	}
	if strings.Contains(body, "Pairing is off") {
		t.Error("pairing is on")
	}
}

func TestHostsHasNoOldTargetsSectionWithoutAny(t *testing.T) {
	rig := newHostsRig(t, true)
	rig.handler.EnableRetiredTargets(RetiredTargets{})
	if strings.Contains(rig.do("GET", "/hosts", hostsBearer(), nil).Body.String(), `id="retired-targets"`) {
		t.Error("an empty section is shown")
	}
}

// Revoking names the stacks still bound to the host before it is confirmed.
func TestRevokeDialogNamesBoundStacks(t *testing.T) {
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
	if err := r.store.SetHost("web", id); err != nil {
		t.Fatal(err)
	}
	if body := page(); !strings.Contains(body, "still bound to edge") || !strings.Contains(body, "<bdi>web</bdi>") {
		t.Fatalf("the bound stack is not named: %s", body)
	}
}
