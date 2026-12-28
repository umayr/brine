package web

import (
	"compress/gzip"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

func taking(session map[string]string, encoding string) map[string]string {
	header := maps.Clone(session)
	header["Accept-Encoding"] = encoding
	return header
}

func unpacked(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	zr, err := gzip.NewReader(w.Body)
	testutil.OK(t, err)
	body, err := io.ReadAll(zr)
	testutil.OK(t, err)
	return string(body)
}

// What a page reads again every few seconds is sent gzipped, and is otherwise
// what a browser without gzip gets.
func TestPolledPartsArePacked(t *testing.T) {
	t.Parallel()
	r := newGroupsRig(t)
	var containers []engine.ContainerInfo
	st := testutil.Stacks(t, "")
	for i := range 20 {
		name := "app" + strconv.Itoa(i)
		testutil.Create(t, st, name, "amends \"x\"\n")
		containers = append(containers, engine.ContainerInfo{ID: hosttest.ContainerID(name), Name: name + "-web", Image: "example/web:1", State: "running", Stack: name})
	}
	useStacks(t, r.handler, st)
	local := hosttest.NewEngine("local-engine", containers...)
	for i := range 20 {
		name := "example/app" + strconv.Itoa(i) + ":1"
		local.AddImage(engine.ImageInfo{ID: hosttest.ImageID(name), Tags: []string{name}})
	}
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(local, nil), st, t.TempDir())
	paired := hosttest.NewEngine("paired-engine")
	for _, c := range containers {
		c.State = "restarting"
		paired.Add(c)
	}
	id, _ := r.pair("edge", agentapi.Access_ACCESS_DEPLOY, paired)
	token := r.session["X-CSRF-Token"]

	for _, path := range []string{"/web/dashboard", "/web/stacks", "/web/containers", "/web/images", "/web/host-groups/" + id, "/web/attention/hosts"} {
		plain := r.get(path)
		packed := r.do("GET", path, taking(r.session, "br, gzip"), nil)
		if plain.Code != 200 || plain.Body.Len() < packFrom || plain.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s without gzip: %d, %d bytes, %v", path, plain.Code, plain.Body.Len(), plain.Header())
			continue
		}
		if strings.Contains(plain.Body.String(), token) {
			t.Errorf("%s holds the CSRF token", path)
		}
		if packed.Header().Get("Content-Encoding") != "gzip" || packed.Header().Get("Content-Length") != strconv.Itoa(packed.Body.Len()) {
			t.Errorf("%s not packed: %v", path, packed.Header())
			continue
		}
		for _, h := range []string{"Content-Type", "Cache-Control", "Vary"} {
			if packed.Header().Get(h) != plain.Header().Get(h) {
				t.Errorf("%s %s: %q, plain %q", path, h, packed.Header().Get(h), plain.Header().Get(h))
			}
		}
		if packed.Header().Get("Vary") != "Accept-Encoding" || !strings.Contains(packed.Header().Get("Content-Security-Policy"), "'nonce-") {
			t.Errorf("%s headers: %v", path, packed.Header())
		}
		small := packed.Body.Len()
		if got := unpacked(t, packed); got != plain.Body.String() {
			t.Errorf("%s: gzip differs from plain", path)
		}
		t.Logf("%s: %d bytes, %d packed", path, plain.Body.Len(), small)
		if w := r.do("GET", path, taking(r.session, "gzip;q=0"), nil); w.Header().Get("Content-Encoding") != "" || w.Body.String() != plain.Body.String() {
			t.Errorf("%s: gzip sent though refused", path)
		}
	}
}

// The length of a gzipped answer tells something of what it holds, so one with
// the CSRF token in it is never gzipped, whoever asks for that.
func TestAnswerWithTheTokenIsNeverPacked(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	h := rig.handler
	rig.router.(chi.Router).Get("/test/packed", func(w http.ResponseWriter, r *http.Request) {
		h.renderPacked(w, r, "stacks/index.html", &stackListData{pageData: h.head(r, "stacks")})
	})
	session := rig.session()
	w := rig.do("GET", "/test/packed", taking(session, "gzip"), nil)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Body.String(), session["X-CSRF-Token"]) {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

// Pages and what arrives line by line are never gzipped.
func TestPagesAndStreamsAreNotPacked(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	header := taking(r.session, "gzip")
	plain := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: %d %v", what, w.Code, w.Header())
		}
	}
	for _, path := range []string{"/", "/stacks", "/stacks/local/web", "/containers", "/settings", "/web/stacks/local/web/host/history"} {
		plain(path, r.do("GET", path, header, nil))
	}
	planned := r.do("POST", "/web/stacks/local/web/host/plan", header, url.Values{})
	plain("plan", planned)
	id := requestID(t, planned.Body.String())
	apply := r.do("POST", "/web/stacks/local/web/host/apply", header, url.Values{"request": {id}})
	pull := r.do("POST", "/web/stacks/local/web/host/update-pull", header, url.Values{})
	for what, w := range map[string]*httptest.ResponseRecorder{"apply": apply, "update-pull": pull} {
		plain(what, w)
		if !w.Flushed {
			t.Errorf("%s was not flushed", what)
		}
	}
	plain("output", r.do("GET", "/web/stacks/local/web/host/output?request="+id, header, nil))
}

// A live stream reaches a browser that takes gzip event by event, while it is
// still open.
func TestLiveStreamArrivesAsItIsSent(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	if _, err := rig.lab.Pair("edge", agentapi.Access_ACCESS_READ_ONLY, service(engineID("eng-1"), true)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rig.router)
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/web/hosts/stream?interval=5&host="+rig.lab.Manager().List()[0].ID, nil)
	testutil.OK(t, err)
	req.Header.Set("Authorization", "Bearer "+hostsToken)
	req.Header.Set("Accept-Encoding", "gzip") // set by hand, so nothing is unpacked here
	resp, err := http.DefaultClient.Do(req)
	testutil.OK(t, err)
	defer resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("headers: %v", resp.Header)
	}
	if events := readEvents(t, resp, func(e sseEvent) bool { return e.Kind == "sample" }); len(events) == 0 || events[len(events)-1].Kind != "sample" {
		t.Fatalf("events: %v", events)
	}
}

func TestAcceptsGzip(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]bool{
		"": false, "br": false, "gzip": true, "br, gzip": true, "gzip;q=0.5": true, "gzip ; q=1": true,
		"gzip;q=0": false, "gzip; q=0.000": false, "gzip;q=junk": false,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", header)
		if acceptsGzip(r) != want {
			t.Errorf("%q: %v", header, !want)
		}
	}
}
