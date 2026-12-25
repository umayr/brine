package server

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// dataHost has one volume whose files are what parts says of each path.
type dataHost struct {
	*syntheticHost
	parts map[string][]*agentapi.ReadFilesResponse
	lists int
	asked []*agentapi.FileRef
	limit uint64
}

func (h *dataHost) ListFilePlaces(_ context.Context, in *agentapi.ListFilePlacesRequest, _ ...grpc.CallOption) (*agentapi.ListFilePlacesResponse, error) {
	h.lists++
	return &agentapi.ListFilePlacesResponse{Places: []*agentapi.FilePlace{
		{Kind: "volume", Name: in.GetStack() + "_data", Mounts: []*agentapi.FileMount{{Service: "web", Target: "/srv"}}},
		{Kind: "volume", Name: "nfs", Closed: "it is not a plain local volume"}}}, nil
}

func (h *dataHost) ListFiles(_ context.Context, in *agentapi.ListFilesRequest, _ ...grpc.CallOption) (*agentapi.ListFilesResponse, error) {
	h.lists++
	h.asked = append(h.asked, in.GetRef())
	if string(in.GetRef().GetPath()) == "gone" {
		return &agentapi.ListFilesResponse{Refusal: &agentapi.Refusal{Reason: "not_found", Detail: "it is not there"}}, nil
	}
	at := timestamppb.New(timestamppb.Now().AsTime())
	return &agentapi.ListFilesResponse{More: true, Entries: []*agentapi.FileEntry{
		{Name: []byte("<b>sub"), Kind: "folder", ModifiedAt: at},
		{Name: []byte("two\nlines"), Kind: "file", SizeBytes: 5, ModifiedAt: at},
		{Name: []byte("big"), Kind: "file", SizeBytes: 3 << 30, ModifiedAt: at},
		{Name: []byte("away"), Kind: "link", Target: []byte("/etc/passwd"), ModifiedAt: at},
		{Name: []byte("fifo"), Kind: "pipe", ModifiedAt: at}}}, nil
}

type partStream struct {
	grpc.ClientStream
	parts []*agentapi.ReadFilesResponse
}

func (s *partStream) Recv() (*agentapi.ReadFilesResponse, error) {
	if len(s.parts) == 0 {
		return nil, io.EOF
	}
	part := s.parts[0]
	s.parts = s.parts[1:]
	return part, nil
}

func (h *dataHost) ReadFiles(_ context.Context, in *agentapi.ReadFilesRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ReadFilesResponse], error) {
	h.asked, h.limit = append(h.asked, in.GetRef()), in.GetMaxBytes()
	return &partStream{parts: h.parts[string(in.GetRef().GetPath())]}, nil
}

func beginPart(name, kind string, size int) *agentapi.ReadFilesResponse {
	return &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Begin{Begin: &agentapi.FileEntry{Name: []byte(name), Kind: kind, SizeBytes: uint64(size)}}}
}

func chunkPart(text string) *agentapi.ReadFilesResponse {
	return &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Chunk{Chunk: []byte(text)}}
}

func refusedPart(detail string) *agentapi.ReadFilesResponse {
	return &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "file_refused", Detail: detail}}}
}

var endPart = &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_End{End: &agentapi.ReadFilesEnd{}}}

type dataRig struct {
	*classFixture
	t        *testing.T
	host     *dataHost
	settings hostdeploy.FileSettingsStore
}

func newDataRig(t *testing.T) *dataRig {
	t.Helper()
	f := newClassFixture(t)
	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("app", "// synthetic\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("away", "// synthetic\n"); err != nil {
		t.Fatal(err)
	}
	if err := stacks.SetHost("away", strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = dir
	host := &dataHost{syntheticHost: &syntheticHost{actions: []string{"up"}, features: []agentapi.Feature{agentapi.Feature_FEATURE_FILES}}, parts: map[string][]*agentapi.ReadFilesResponse{}}
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(labelEngine{}, nil), Stacks: stacks, Auth: f.authn, Hosts: &deploys.Hosts{Local: host}})
	return &dataRig{classFixture: f, t: t, host: host, settings: hostdeploy.FileSettingsStore{Dir: dir}}
}

func (rig *dataRig) open() {
	rig.t.Helper()
	if err := rig.settings.Save(hostdeploy.FileSettings{On: true, MaxBytes: 1 << 30, Hosts: []string{hostdeploy.LocalHost}}); err != nil {
		rig.t.Fatal(err)
	}
}

func at(path string) url.Values {
	return url.Values{"kind": {"volume"}, "name": {"app_data"}, "path": {base64.RawURLEncoding.EncodeToString([]byte(path))}}
}

func (rig *dataRig) post(path string, form url.Values) *httptest.ResponseRecorder {
	return rig.send(rig.submit(rig.owner, "/web/stacks/app"+path, form))
}

var dataRoutes = []string{"/data", "/data/view", "/data/download"}

func TestStackDataIsForAnOwnersBrowser(t *testing.T) {
	rig := newDataRig(t)
	rig.open()
	viewer, deployer := rig.session(t, "sso:viewer", auth.RoleViewer), rig.session(t, "sso:deployer", auth.RoleDeployer)
	token := rig.token(t, "owner-token", auth.RoleOwner)
	propose := rig.proposeToken(t, "bot", "app")
	for _, route := range append(slices.Clone(dataRoutes), "settings") {
		path := "/web/stacks/app" + route
		if route == "settings" {
			path = "/settings/files"
		}
		bearer := func(token string) *http.Request {
			r := fixtureRequest(http.MethodPost, path, at("a").Encode())
			r.Header.Set("Authorization", "Bearer "+token)
			return r
		}
		noToken := rig.submit(rig.owner, path, at("a"))
		noToken.Body = io.NopCloser(strings.NewReader(at("a").Encode()))
		noToken.ContentLength = int64(len(at("a").Encode()))
		for who, r := range map[string]*http.Request{
			"signed out":   fixtureRequest(http.MethodPost, path, at("a").Encode()),
			"viewer":       rig.submit(viewer, path, at("a")),
			"deployer":     rig.submit(deployer, path, at("a")),
			"owner token":  bearer(token),
			"API token":    bearer(rig.ownerToken),
			"agent token":  bearer(propose),
			"without CSRF": noToken,
		} {
			if w := rig.send(r); w.Code != 401 && w.Code != 403 && !(who == "signed out" && w.Code == 303) {
				t.Errorf("%s: %s got %d", route, who, w.Code)
			}
		}
	}
	for _, p := range []principal{viewer, deployer} {
		if w := rig.send(rig.as(p, false, "GET", "/stacks/app")); w.Code != 200 || strings.Contains(w.Body.String(), "panel-Files") {
			t.Error("the tab is shown to an account that cannot use it:", w.Code)
		}
	}
	if rig.host.lists != 0 || len(rig.host.asked) != 0 {
		t.Error("the agent was asked")
	}
}

func TestStackDataIsClosedUntilItIsAllowed(t *testing.T) {
	rig := newDataRig(t)
	closed := func(what, stack string) {
		t.Helper()
		for _, route := range dataRoutes {
			if w := rig.send(rig.submit(rig.owner, "/web/stacks/"+stack+route, at("a"))); w.Code != 404 {
				t.Errorf("%s: %s %d", what, route, w.Code)
			}
		}
		if w := rig.send(rig.as(rig.owner, false, "GET", "/stacks/"+stack)); strings.Contains(w.Body.String(), "panel-Files") {
			t.Errorf("%s: the tab is shown", what)
		}
	}
	closed("at first", "app")
	for what, s := range map[string]hostdeploy.FileSettings{
		"no host":  {On: true, MaxBytes: 1 << 20},
		"off":      {MaxBytes: 1 << 20, Hosts: []string{"local"}},
		"any host": {On: true, MaxBytes: 1 << 20, Hosts: []string{""}},
	} {
		if err := rig.settings.Save(s); err != nil {
			t.Fatal(err)
		}
		closed(what, "app")
	}
	rig.open()
	closed("a stack on another host", "away")
	closed("no such stack", "missing")
	for _, text := range []string{`{"version":1,"on":true,"max_bytes":9,"hosts":["local"]`, `{"version":2,"on":true,"max_bytes":9,"hosts":["local"]}`, `{"version":1,"on":true,"max_bytes":9,"hosts":["local"],"else":1}`} {
		if err := os.WriteFile(filepath.Join(rig.settings.Dir, "files.json"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		closed("damaged settings", "app")
	}
	if rig.host.lists != 0 || len(rig.host.asked) != 0 {
		t.Error("the agent was asked")
	}
	rig.open()
	if w := rig.send(rig.as(rig.owner, false, "GET", "/stacks/app")); !strings.Contains(w.Body.String(), "panel-Files") {
		t.Error("no tab once it is allowed")
	}
}

func TestStackDataIsListed(t *testing.T) {
	rig := newDataRig(t)
	rig.open()
	w := rig.post("/data", url.Values{})
	for _, want := range []string{"app_data", "web at /srv", "it is not a plain local volume"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%d without %q: %s", w.Code, want, w.Body)
		}
	}
	body := rig.post("/data", at("a/b\xff")).Body.String()
	for _, want := range []string{"&lt;b&gt;sub", `&#34;two\nlines&#34;`, "over the limit of 1.0 GB", "link to <bdi>/etc/passwd", "pipe", "Only the first 5", `<bdi>&#34;b\xff&#34;</bdi>`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in %s", want, body)
		}
	}
	if last := rig.host.asked[len(rig.host.asked)-1]; last.GetStack() != "app" || string(last.GetPath()) != "a/b\xff" {
		t.Error(last)
	}
	if body := rig.post("/data", at("gone")).Body.String(); !strings.Contains(body, "it is not there") || !strings.Contains(body, ">All<") {
		t.Error(body)
	}
	if w := rig.post("/data", url.Values{"kind": {"volume"}, "path": {"%%%"}}); w.Code != 400 {
		t.Error(w.Code)
	}
	rig.host.features = nil
	if body := rig.post("/data", url.Values{}).Body.String(); !strings.Contains(body, "Update it first") {
		t.Error("an older agent:", body)
	}
}

func TestStackDataIsShownAsText(t *testing.T) {
	rig := newDataRig(t)
	rig.open()
	rig.host.parts = map[string][]*agentapi.ReadFilesResponse{
		"text":   {beginPart("text", "file", 9), chunkPart("<script>"), chunkPart("x"), endPart},
		"binary": {beginPart("binary", "file", 3), chunkPart("a\x00b"), endPart},
		"folder": {beginPart("folder", "folder", 0), chunkPart("the tar"), endPart},
		"half":   {beginPart("half", "file", 9), chunkPart("the first part")},
		"big":    {refusedPart("it is larger than the limit")},
	}
	for path, want := range map[string]string{"text": "&lt;script&gt;x</pre>", "binary": "binary file", "folder": "Only a file", "half": "before all of it was sent", "big": "larger than the limit"} {
		w := rig.post("/data/view", at(path))
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "the first part") || strings.Contains(w.Body.String(), "the tar") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if rig.host.limit != 256<<10 {
		t.Error("asked for", rig.host.limit)
	}
}

func TestStackDataIsDownloadedWholeOrNotAtAll(t *testing.T) {
	rig := newDataRig(t)
	rig.open()
	text := strings.Repeat("0123456789", 20000)
	rig.host.parts = map[string][]*agentapi.ReadFilesResponse{
		"a/page.html": {beginPart("page.html", "file", len(text)), chunkPart(text), endPart},
		"folder":      {beginPart("fol\"\nder", "folder", 0), chunkPart(text), endPart},
		"cut file":    {beginPart("f", "file", len(text)), chunkPart(text[:70000]), refusedPart("it changed while it was read")},
		"cut folder":  {beginPart("f", "folder", 0), chunkPart(text), refusedPart("it is larger than the limit")},
		"no end":      {beginPart("f", "folder", 0), chunkPart(text)},
		"empty":       {beginPart("f", "folder", 0), refusedPart("it is larger than the limit")},
		"over":        {refusedPart("it is larger than the limit")},
	}
	server := httptest.NewServer(rig.s.router)
	defer server.Close()
	get := func(path string) (*http.Response, string, error) {
		t.Helper()
		r := rig.submit(rig.owner, "/web/stacks/app/data/download", at(path))
		r.RequestURI, r.Host = "", ""
		r.URL, _ = url.Parse(server.URL + "/web/stacks/app/data/download")
		r.Header.Del("HX-Request")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			return nil, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res, string(body), err
	}
	for path, name := range map[string]string{"a/page.html": "page.html", "folder": "fol__der.tar"} {
		res, body, err := get(path)
		if err != nil || res.StatusCode != 200 || body != text {
			t.Fatal(path, err, len(body))
		}
		h := res.Header
		if h.Get("Content-Disposition") != "attachment; filename="+name || h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Error(path, h)
		}
		if (res.ContentLength == int64(len(text))) != (path != "folder") {
			t.Error(path, "says it is", res.ContentLength, "long")
		}
	}
	if rig.host.limit != 1<<30 {
		t.Error("asked for", rig.host.limit)
	}
	for _, path := range []string{"cut file", "cut folder", "no end", "empty"} {
		if _, body, err := get(path); err == nil {
			t.Errorf("%s: %d bytes that look whole", path, len(body))
		}
	}
	res, body, err := get("over")
	if err != nil || res.StatusCode != 409 || res.Header.Get("Content-Disposition") != "" || !strings.Contains(body, "larger than the limit") || !strings.Contains(body, "/stacks/app?tab=files") {
		t.Error(res.StatusCode, body, err)
	}
}

func TestLookingIntoAStacksDataIsRecorded(t *testing.T) {
	rig := newDataRig(t)
	rig.open()
	long := strings.Repeat("long/", 100) + "end"
	const content = "synthetic-content"
	rig.host.parts = map[string][]*agentapi.ReadFilesResponse{
		"a/b":  {beginPart("b", "file", len(content)), chunkPart(content), endPart},
		long:   {beginPart("end", "file", len(content)), chunkPart(content), endPart},
		"over": {refusedPart("it is larger than the limit")},
	}
	for range 3 {
		rig.post("/data", at("a"))
	}
	rig.post("/data/view", at("a/b"))
	rig.post("/data/view", at("a/b"))
	rig.post("/data/download", at(long))
	rig.post("/data/download", at("over"))
	rig.s.audit.Flush()
	page, err := rig.s.audit.Read("", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range slices.Backward(page.Entries) {
		if strings.HasPrefix(e.Action, "stack.data.") {
			got = append(got, strings.TrimPrefix(e.Action, "stack.data.")+" "+e.Object+" "+string(e.Result))
			if e.Stack != "app" || e.Host != audit.LocalHost || e.Action == "stack.data.list" && len(got) > 5 && e.Count != 2 {
				t.Errorf("%+v", e)
			}
		}
	}
	want := []string{"list app accepted", "view volume app_data: /a/b accepted", "view volume app_data: /a/b accepted", "download volume app_data: /" + long + " accepted", "download volume app_data: /over invalid", "list app accepted"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	log, err := os.ReadFile(filepath.Join(rig.s.Config.EffectiveAuditDir(), audit.FileName))
	if err != nil || strings.Contains(string(log), content) {
		t.Error("the content is in the log", err)
	}
}

func TestOpeningMoreOfStacksDataNeedsThePassword(t *testing.T) {
	rig := newDataRig(t)
	post := func(status int, on bool, limit, password string, hosts ...string) string {
		t.Helper()
		form := url.Values{"limit": {limit}, "password": {password}, "host": hosts}
		if on {
			form.Set("on", "on")
		}
		w := rig.send(rig.submit(rig.owner, "/settings/files", form))
		if w.Code != status {
			t.Fatalf("%d, want %d: %s", w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	state := func(on bool, limit uint64, hosts int) {
		t.Helper()
		if got, err := rig.settings.Load(); err != nil || got.On != on || got.MaxBytes != limit || len(got.Hosts) != hosts {
			t.Fatal(got, err)
		}
	}
	body := rig.send(rig.as(rig.owner, false, "GET", "/settings/files")).Body.String()
	if !strings.Contains(body, `value="1024"`) || !strings.Contains(body, `value="local"`) || strings.Contains(body, `name="on" checked`) || strings.Contains(body, `value="local" checked`) {
		t.Error("the page is not as it is at first")
	}
	state(false, 1<<30, 0)
	post(403, true, "1024", "")
	post(403, false, "1024", "", "local")
	post(403, false, "2048", "wrong")
	post(400, true, "0", rig.password)
	post(400, true, "1.5", rig.password)
	state(false, 1<<30, 0)
	post(200, true, "1024", rig.password, "local", "unknown")
	state(true, 1<<30, 1)
	post(403, true, "1025", "", "local")
	post(200, true, "10", "", "local") // less than before
	state(true, 10<<20, 1)
	post(200, false, "10", "")
	state(false, 10<<20, 0)
	if err := os.WriteFile(filepath.Join(rig.settings.Dir, "files.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	post(403, false, "10", "")
	post(200, false, "10", rig.password)
	state(false, 10<<20, 0)
}
