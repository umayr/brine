package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

func image(tag string, size int64) engine.ImageInfo {
	return engine.ImageInfo{Tags: []string{tag}, Size: size, Created: time.Now().Add(-time.Hour)}
}

func TestImagesAndResourcesPagesAreUnchangedWithoutPairedHosts(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	for path, want := range map[string]string{"/resources/images": `id="images-body"`, "/resources/networks": `id="resources-lists"`, "/resources/volumes": `id="resources-lists"`} {
		page := rig.get(path).Body.String()
		if !strings.Contains(page, want) || strings.Contains(page, "data-host-group") || strings.Contains(page, "ui-host-select") || strings.Contains(page, "pull-host") {
			t.Errorf("%s changed without paired hosts", path)
		}
	}
	// A page for an owner with hosts off, and a signed-out request, is the same.
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(hosttest.NewEngine("e"), nil)})
	if h.fleetOn(nil) {
		t.Error("groups on without hosts")
	}
}

// The old address of the lists opens the first tab, and a host's networks or
// volumes are read only when one of the two is asked for.
func TestResourcesTabs(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e"))
	for from, to := range map[string]string{"/resources": "/resources/images", "/resources?host=" + id: "/resources/images?host=" + id} {
		if w := rig.get(from); w.Code != http.StatusSeeOther || w.Header().Get("Location") != to {
			t.Errorf("%s: %d %s", from, w.Code, w.Header().Get("Location"))
		}
	}
	for _, list := range []string{"networks", "volumes"} {
		if page := rig.get("/resources/" + list).Body.String(); !strings.Contains(page, "kind=resources&amp;list="+list) {
			t.Errorf("%s: its groups are not asked for", list)
		}
	}
	for _, bad := range []string{"", "&list=images"} {
		if w := rig.get("/web/host-groups/" + id + "?kind=resources" + bad); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
}

func TestImagesPageGroupsByHostAndOffersPullHosts(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	a, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
	b, _ := rig.pair("beta", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("eb"))
	page := rig.get("/resources/images").Body.String()
	iLocal, iA, iB := strings.Index(page, `data-host-group="local"`), strings.Index(page, `data-host-group="`+a+`"`), strings.Index(page, `data-host-group="`+b+`"`)
	if iLocal < 0 || iA < iLocal || iB < iA || !strings.Contains(page, `hx-get="/web/host-groups/`+a+`?kind=images"`) {
		t.Fatalf("groups: %d %d %d", iLocal, iA, iB)
	}
	if !strings.Contains(page, `<option value="`+b+`" disabled>beta · read-only agent</option>`) || !strings.Contains(page, `<option value="`+a+`">alpha</option>`) {
		t.Errorf("the pull host select: %s", page)
	}
	only := rig.get("/resources/images?host=" + b).Body.String()
	if strings.Contains(only, `data-host-group="`+a+`"`) || !strings.Contains(only, `data-host-group="`+b+`"`) {
		t.Error("?host= did not narrow the page")
	}
	// A read-only host is not the default.
	if strings.Contains(only, `value="`+b+`" selected disabled`) {
		t.Error("a read-only host was preselected")
	}
	if w := rig.get("/resources/images?host=nope"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}
	if rig.get("/web/host-groups/"+a+"?kind=nope").Code != http.StatusBadRequest {
		t.Error("an unknown kind was accepted")
	}
}

func TestImageGroupRowsAndStates(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	same := image("nginx:1", 11<<20)
	other := image("nginx:1", 22<<20)
	ea, eb := hosttest.NewEngine("ea", running("web")), hosttest.NewEngine("eb")
	ea.AddImage(same)
	eb.AddImage(other)
	rig.local.AddImage(image("nginx:1", 33<<20))
	// Only what nothing uses can be removed.
	ea.AddImage(image("idle:1", 1<<20))
	rig.local.AddImage(image("idle:1", 1<<20))
	a, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, ea)
	b, _ := rig.pair("beta", agentapi.Access_ACCESS_READ_ONLY, eb)
	get := func(id string) string { return rig.get("/web/host-groups/" + id + "?kind=images").Body.String() }

	ga, gb, gl := get(a), get(b), get("local")
	for _, tc := range []struct{ name, body, size string }{{"alpha", ga, "11.0 MB"}, {"beta", gb, "22.0 MB"}, {"local", gl, "33.0 MB"}} {
		if !strings.Contains(tc.body, `data-host-state="rows"`) || !strings.Contains(tc.body, "nginx:1") || !strings.Contains(tc.body, tc.size) {
			t.Errorf("%s: %s", tc.name, tc.body)
		}
	}
	// ea's image is used by its container; the container has the image name.
	if strings.Contains(gb, "data-image-remove") {
		t.Errorf("read-only host offers removal: %s", gb)
	}
	if !strings.Contains(ga, `data-url="/web/hosts/`+a+`/images/`) || !strings.Contains(gl, `data-url="/api/images/`) {
		t.Errorf("remove urls: %s", ga)
	}
	if !strings.Contains(ga, "web") {
		t.Errorf("used by: %s", ga)
	}

	// Empty is empty, not unavailable.
	empty, _ := rig.pair("empty", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ee"))
	if g := get(empty); !strings.Contains(g, "No images") || strings.Contains(g, "not readable") {
		t.Errorf("empty: %s", g)
	}
	// The engine is down: stale after a good read, unavailable before one.
	ea.SetDown(true)
	if g := get(a); !strings.Contains(g, `data-host-state="stale"`) || !strings.Contains(g, "nginx:1") {
		t.Errorf("stale: %s", g)
	}
	down, _ := rig.pair("down", agentapi.Access_ACCESS_DEPLOY, func() *hosttest.Engine { e := hosttest.NewEngine("ed"); e.SetDown(true); return e }())
	if g := get(down); !strings.Contains(g, `data-host-state="unavailable"`) || !strings.Contains(g, "Engine unavailable") || strings.Contains(g, "ui-host-group-count") {
		t.Errorf("unavailable: %s", g)
	}
	// Slow: the read ends at its deadline.
	rig.handler.fleet.engines.Timeout = 100 * time.Millisecond
	slow := hosttest.NewEngine("es")
	slow.SetListDelay(2 * time.Second)
	sid, _ := rig.pair("slow", agentapi.Access_ACCESS_DEPLOY, slow)
	if g := get(sid); !strings.Contains(g, `data-host-state="timeout"`) || !strings.Contains(g, "Retry") {
		t.Errorf("timeout: %s", g)
	}
}

func TestResourceGroupKeepsUnreadableApartFromEmpty(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	yes := true
	eng := hosttest.NewEngine("e")
	eng.SetResources(engine.ResourceInventory{
		Networks:            []engine.NetworkResource{{ID: "abcdef0123456789", Name: "appnet", Driver: "bridge", Scope: "local", Subnets: []string{"10.1.0.0/24"}, Containers: []string{"web"}, UnusedCandidate: &yes}},
		Volumes:             nil, // could not be read
		AttachmentsComplete: false,
	})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	group := func(list string) string {
		return rig.get("/web/host-groups/" + id + "?kind=resources&list=" + list).Body.String()
	}
	n, v := group("networks"), group("volumes")
	for _, want := range []string{`data-host-state="rows"`, "appnet", "Use not fully known", "probably unused", `ui-host-group-count">1<`} {
		if !strings.Contains(n, want) {
			t.Errorf("missing %q in %s", want, n)
		}
	}
	if !strings.Contains(v, "Volumes not readable") || strings.Contains(v, "No volumes") || strings.Contains(v, "ui-host-group-count") {
		t.Errorf("an unreadable list is shown as empty, or has a count: %s", v)
	}
	if strings.Contains(n+v, "delete") || strings.Contains(n+v, "Remove") {
		t.Errorf("there is an action: %s", n+v)
	}
	// Both empty lists are empty.
	eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{}, Volumes: []engine.VolumeResource{}, AttachmentsComplete: true})
	n, v = group("networks"), group("volumes")
	if !strings.Contains(n, "No networks") || !strings.Contains(v, "No volumes") || strings.Contains(n+v, "not fully known") {
		t.Errorf("empty: %s %s", n, v)
	}
	// Neither list read: the read failed.
	eng.SetResources(engine.ResourceInventory{})
	if f := group("volumes"); !strings.Contains(f, "could not be read") && !strings.Contains(f, "stale") {
		t.Errorf("both unset: %s", f)
	}
}

func pull(id string) string { return "/web/hosts/" + id + "/images/pull" }

func TestHostImagePullDenials(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	form := url.Values{"ref": {"alpine"}}
	if w := rig.do("POST", pull(id), nil, form); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
	if w := rig.do("POST", pull(id), map[string]string{"Cookie": rig.session["Cookie"]}, form); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	if w := rig.do("POST", pull(id), hostsBearer(), form); w.Code != http.StatusForbidden {
		t.Errorf("API token: %d", w.Code)
	}
	if w := rig.do("GET", pull(id), rig.session, nil); w.Code == http.StatusOK {
		t.Errorf("GET: %d", w.Code)
	}
	if len(eng.Pulls()) != 0 {
		t.Fatalf("a refused request pulled: %v", eng.Pulls())
	}
	rig.handler.fleet = nil
	if w := rig.post(pull(id), form); w.Code != http.StatusNotFound {
		t.Errorf("hosts off: %d", w.Code)
	}
}

func TestHostImagePullRefusals(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	ro := hosttest.NewEngine("ero")
	rid, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, ro)
	w := rig.post(pull(rid), url.Values{"ref": {"alpine"}})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ro's agent is read-only. To allow changes") || len(ro.Pulls()) != 0 {
		t.Errorf("read-only early refusal: %d %s %v", w.Code, w.Body, ro.Pulls())
	}
	if w.Header().Get("X-Brine-Alert") == "" {
		t.Error("the refusal is not shown in the dialog")
	}
	// The agent decides when Brine thought deploy.
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(thinksDeploy{rig.lab.Manager()}, rig.lab.Manager())
	w = rig.post(pull(rid), url.Values{"ref": {"alpine"}})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only. To allow changes") || len(ro.Pulls()) != 0 {
		t.Errorf("agent refusal: %d %s", w.Code, w.Body)
	}
	// Unknown access does not allow.
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(unknownAccess{rig.lab.Manager()}, rig.lab.Manager())
	w = rig.post(pull(rid), url.Values{"ref": {"alpine"}})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Access unknown") {
		t.Errorf("unknown access: %d %s", w.Code, w.Body)
	}
}

func TestHostImagePullOutcomes(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)

	w := rig.post(pull(id), url.Values{"ref": {"alpine"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ui-alert-waiting") || len(eng.Pulls()) != 1 {
		t.Fatalf("pull: %d %s %v", w.Code, w.Body, eng.Pulls())
	}
	if g := rig.get("/web/host-groups/" + id + "?kind=images").Body.String(); !strings.Contains(g, "alpine") {
		t.Errorf("the pulled image is not listed: %s", g)
	}
	// A stream that breaks is unknown, and is asked once.
	eng.BreakPulls(true)
	w = rig.post(pull(id), url.Values{"ref": {"redis"}})
	if !strings.Contains(w.Body.String(), "ui-alert-unknown") || !strings.Contains(w.Body.String(), "could not be confirmed") || strings.Contains(w.Body.String(), "ui-alert-waiting") {
		t.Errorf("broken stream: %s", w.Body)
	}
	if n := len(eng.Pulls()); n != 2 {
		t.Errorf("the broken pull was retried: %v", eng.Pulls())
	}
	if w := rig.post(pull(id), url.Values{}); w.Code != http.StatusBadRequest {
		t.Errorf("no reference: %d", w.Code)
	}
}

func TestHostImageRemove(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	img := image("nginx:1", 1<<20)
	eng.AddImage(img)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	ro, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("er"))
	full := hosttest.ImageID("nginx:1")
	path := "/web/hosts/" + id + "/images/" + full + "/remove"
	if w := rig.do("POST", path, nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
	if w := rig.do("POST", path, map[string]string{"Cookie": rig.session["Cookie"]}, nil); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	if w := rig.do("POST", path, hostsBearer(), nil); w.Code != http.StatusForbidden {
		t.Errorf("API token: %d", w.Code)
	}
	if w := rig.post("/web/hosts/"+ro+"/images/"+full+"/remove", nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
		t.Errorf("read-only: %d %s", w.Code, w.Body)
	}
	if len(eng.Removed()) != 0 {
		t.Fatal("a refused request removed an image")
	}
	if w := rig.post(path, nil); w.Code != http.StatusNoContent || len(eng.Removed()) != 1 {
		t.Errorf("remove: %d %v", w.Code, eng.Removed())
	}
	if w := rig.post(path, nil); w.Code != http.StatusNotFound {
		t.Errorf("gone: %d", w.Code)
	}
	eng.AddImage(image("localhost/dill-kept/s/w:1-abc", 1<<20))
	kept := "/web/hosts/" + id + "/images/" + hosttest.ImageID("localhost/dill-kept/s/w:1-abc") + "/remove"
	if w := rig.post(kept, nil); w.Code != http.StatusConflict || len(eng.Removed()) != 1 {
		t.Errorf("kept: %d %v", w.Code, eng.Removed())
	}
	// The image of saved data is kept under a tag of its own, and said so.
	held := "localhost/dill-snapshot/0123456789abcdef/fedcba9876543210:00112233445566778899aabbccddeeff"
	eng.AddImage(image(held, 1<<20))
	w := rig.post("/web/hosts/"+id+"/images/"+hosttest.ImageID(held)+"/remove", nil)
	if w.Code != http.StatusConflict || len(eng.Removed()) != 1 || !strings.Contains(w.Header().Get("HX-Trigger"), "Kept for a snapshot") {
		t.Errorf("snapshot: %d %v %v %s", w.Code, eng.Removed(), w.Header(), w.Body)
	}
	if page := rig.get("/web/host-groups/" + id + "?kind=images").Body.String(); !strings.Contains(page, "<dd>Kept for a snapshot</dd>") || strings.Contains(page, hosttest.ImageID(held)+"/remove") {
		t.Errorf("page: %s", page)
	}
}

const registryRef = "registry.example.com/team/app:1"

func credentialForm(mutate func(url.Values)) url.Values {
	v := url.Values{"ref": {registryRef}, "registry": {"registry.example.com"}, "registry_user": {"deployer"}, "registry_password": {"s3cret-pull-token"}}
	if mutate != nil {
		mutate(v)
	}
	return v
}

func TestHostImagePullWithRegistryCredentials(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	w := rig.post(pull(id), credentialForm(nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ui-alert-waiting") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("pull: %d %v %s", w.Code, w.Header(), w.Body)
	}
	got := eng.CredentialPulls()
	if len(got) != 1 || got[0].Registry != "registry.example.com" || got[0].Username != "deployer" || got[0].Password != "s3cret-pull-token" {
		t.Fatalf("the engine was not given the credentials for this pull: %+v", got)
	}
	if p := eng.Pulls(); len(p) != 1 || p[0] != registryRef {
		t.Fatalf("pulled %v", p)
	}
	for _, seen := range []string{w.Body.String(), rig.get("/web/host-groups/" + id + "?kind=images").Body.String(), rig.get("/resources/images").Body.String()} {
		if strings.Contains(seen, "s3cret-pull-token") || strings.Contains(seen, "deployer") {
			t.Fatalf("a credential was shown: %.200s", seen)
		}
	}
	// A plain pull afterwards carries none.
	rig.post(pull(id), url.Values{"ref": {"alpine"}})
	if len(eng.CredentialPulls()) != 1 {
		t.Fatal("credentials were reused for a later pull")
	}
}

func TestHostImagePullCredentialDenials(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	ro := hosttest.NewEngine("ro")
	roID, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, ro)
	for name, c := range map[string]struct {
		path    string
		form    url.Values
		headers map[string]string
		want    int
	}{
		"anonymous":            {pull(id), credentialForm(nil), nil, http.StatusUnauthorized},
		"API token":            {pull(id), credentialForm(nil), hostsBearer(), http.StatusForbidden},
		"no CSRF":              {pull(id), credentialForm(nil), map[string]string{"Cookie": rig.session["Cookie"]}, http.StatusForbidden},
		"other registry":       {pull(id), credentialForm(func(v url.Values) { v.Set("registry", "other.example.com") }), rig.session, http.StatusBadRequest},
		"upper case":           {pull(id), credentialForm(func(v url.Values) { v.Set("registry", "Registry.example.com") }), rig.session, http.StatusBadRequest},
		"an address":           {pull(id), credentialForm(func(v url.Values) { v.Set("registry", "10.0.0.1"); v.Set("ref", "10.0.0.1/team/app:1") }), rig.session, http.StatusBadRequest},
		"docker hub":           {pull(id), credentialForm(func(v url.Values) { v.Set("registry", "docker.io"); v.Set("ref", "docker.io/library/alpine") }), rig.session, http.StatusBadRequest},
		"no password":          {pull(id), credentialForm(func(v url.Values) { v.Del("registry_password") }), rig.session, http.StatusBadRequest},
		"no user":              {pull(id), credentialForm(func(v url.Values) { v.Del("registry_user") }), rig.session, http.StatusBadRequest},
		"no registry":          {pull(id), credentialForm(func(v url.Values) { v.Del("registry") }), rig.session, http.StatusBadRequest},
		"duplicate password":   {pull(id), credentialForm(func(v url.Values) { v.Add("registry_password", "x") }), rig.session, http.StatusBadRequest},
		"duplicate reference":  {pull(id), credentialForm(func(v url.Values) { v.Add("ref", "registry.example.com/other:1") }), rig.session, http.StatusBadRequest},
		"credentials in query": {pull(id) + "?registry_password=s3cret-pull-token", credentialForm(nil), rig.session, http.StatusBadRequest},
		"reference in query":   {pull(id) + "?ref=" + registryRef, credentialForm(nil), rig.session, http.StatusBadRequest},
		"read-only host":       {pull(roID), credentialForm(nil), rig.session, http.StatusForbidden},
	} {
		w := rig.do("POST", c.path, c.headers, c.form)
		if w.Code != c.want {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "s3cret-pull-token") {
			t.Errorf("%s: the response repeats the password", name)
		}
	}
	if len(eng.CredentialPulls()) != 0 || len(eng.Pulls()) != 0 || len(ro.CredentialPulls()) != 0 || len(ro.Pulls()) != 0 {
		t.Fatalf("a refused request reached a host: %v %v %v %v", eng.CredentialPulls(), eng.Pulls(), ro.CredentialPulls(), ro.Pulls())
	}
}

// A pull whose stream breaks has an unknown result, with or without credentials,
// and is asked once.
func TestHostImagePullWithCredentialsIsNeverRetried(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	eng.BreakPulls(true)
	w := rig.post(pull(id), credentialForm(nil))
	if !strings.Contains(w.Body.String(), "ui-alert-unknown") || strings.Contains(w.Body.String(), "ui-alert-waiting") || strings.Contains(w.Body.String(), "s3cret-pull-token") {
		t.Errorf("broken stream: %s", w.Body)
	}
	if n := len(eng.CredentialPulls()); n != 1 {
		t.Errorf("the broken pull was retried: %d", n)
	}
}

// An error the engine reports in its progress is a known failure, with or
// without credentials, and shows no registry text. A broken stream stays unknown.
func TestHostImagePullEngineReportedErrorIsKnown(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	eng.FailPulls(true)
	for name, form := range map[string]url.Values{
		"plain":       {"ref": {registryRef}},
		"credentials": credentialForm(nil),
	} {
		w := rig.post(pull(id), form)
		body := w.Body.String()
		if !strings.Contains(body, "ui-alert-wrong") || !strings.Contains(body, "alpha reported an image pull error, such as a refused login or a missing image. Nothing was pulled.") || strings.Contains(body, "could not be confirmed") {
			t.Errorf("%s: not a known failure: %s", name, body)
		}
		if strings.Contains(body, "synthetic-registry-text") || strings.Contains(body, "s3cret-pull-token") {
			t.Errorf("%s: the page repeats registry text or the password: %s", name, body)
		}
	}
	// An engine that answers the pull with a refusal, as Podman does for a wrong
	// login, is the same known failure.
	eng.FailPulls(false)
	eng.RefusePulls(true)
	for name, form := range map[string]url.Values{"plain": {"ref": {registryRef}}, "credentials": credentialForm(nil)} {
		w := rig.post(pull(id), form)
		body := w.Body.String()
		if !strings.Contains(body, "ui-alert-wrong") || !strings.Contains(body, "alpha reported an image pull error, such as a refused login or a missing image. Nothing was pulled.") || strings.Contains(body, "could not be confirmed") || strings.Contains(body, "synthetic-registry-text") || strings.Contains(body, "s3cret-pull-token") {
			t.Errorf("%s: a refused pull is not a known failure: %s", name, body)
		}
	}
	eng.RefusePulls(false)
	eng.BreakPulls(true)
	if w := rig.post(pull(id), credentialForm(nil)); !strings.Contains(w.Body.String(), "ui-alert-unknown") || !strings.Contains(w.Body.String(), "could not be confirmed") {
		t.Errorf("a broken stream is no longer unknown: %s", w.Body)
	}
}
