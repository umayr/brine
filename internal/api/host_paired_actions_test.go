package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// managedContainer is a Dill-managed container of the stack demo, service web.
func managedContainer(name string, labels map[string]string) engine.ContainerInfo {
	if labels == nil {
		labels = map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}
	}
	stack := labels["dill.stack"]
	return engine.ContainerInfo{Name: name, Image: "nginx:1", State: "running", Status: "Up", Stack: stack, Labels: labels}
}

// A managed container's start and restart on a paired host go through the
// reviewed path for its one service, as the host's page does; nothing is changed
// on the host directly.
func TestPairedDillServiceStartAndRestartGoThroughTheReviewedPath(t *testing.T) {
	t.Parallel()
	d := newDeleteRig(t)
	d.eng.Add(managedContainer("demo-web", nil))
	for _, tc := range []struct{ verb, done string }{{"start", "started"}, {"restart", "restarted"}} {
		w := d.do("POST", "/api/containers/"+hosttest.ContainerID("demo-web")+"/"+tc.verb+"?host="+d.host, "", true)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"`+tc.done+`"`) {
			t.Errorf("%s: %d %s", tc.verb, w.Code, w.Body)
		}
	}
	if got := strings.Join(d.fake.calls, ","); got != "service:start:demo:web,service:restart:demo:web" {
		t.Errorf("through the reviewed path: %s", got)
	}
	if got := d.eng.Changes(); len(got) != 0 {
		t.Errorf("the host's engine was changed directly: %v", got)
	}
}

// Each of these is refused or unknown, and the engine is never changed directly.
func TestPairedDillServiceChangesAreRefusedWhenNotWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, container, verb string
		labels                map[string]string
		ownStack, stackHost   string
		host                  func(*testing.T, *deleteRig)
		status                int
		code                  string
	}{
		{name: "stack deploys elsewhere", container: "demo-web", verb: "start", stackHost: "elsewhere", status: http.StatusConflict, code: managedText},
		{name: "labels disagree", container: "demo-odd", verb: "start", labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web"}, ownStack: "other", status: http.StatusConflict, code: managedText},
		{name: "secret enabled", container: "demo-web", verb: "start", labels: map[string]string{"dill.managed": "true", "dill.stack": "demo", "dill.service": "web", "dill.secret-enabled": "true"}, status: http.StatusConflict, code: managedText},
		{name: "stop is not a start", container: "demo-web", verb: "stop", status: http.StatusConflict, code: managedText},
		{name: "refused by the reviewed path", container: "demo-web", verb: "start", host: func(t *testing.T, d *deleteRig) {
			// Gone between the route's read of the stack and the deploy's.
			d.api.Deploys = newDeployRig(t, testutil.Stacks(t, "")).service
		}, status: http.StatusNotFound, code: "was refused (admission_denied)"},
		{name: "failed", container: "demo-web", verb: "restart", host: func(_ *testing.T, d *deleteRig) { d.fake.Outcome = "failed" }, status: http.StatusBadGateway, code: "failed"},
		{name: "unknown", container: "demo-web", verb: "restart", host: func(_ *testing.T, d *deleteRig) { d.fake.NoResult = true }, status: http.StatusAccepted, code: `"status":"unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeleteRig(t)
			if tc.stackHost != "" {
				testutil.OK(t, d.stacks.SetHost("demo", tc.stackHost))
			}
			c := managedContainer(tc.container, tc.labels)
			if tc.ownStack != "" {
				c.Stack = tc.ownStack
			}
			d.eng.Add(c)
			if tc.host != nil {
				tc.host(t, d)
			}
			w := d.do("POST", "/api/containers/"+hosttest.ContainerID(tc.container)+"/"+tc.verb+"?host="+d.host, "", true)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
				t.Fatalf("%d %s; want %d containing %q", w.Code, w.Body, tc.status, tc.code)
			}
			if got := d.eng.Changes(); len(got) != 0 {
				t.Errorf("the host's engine was changed directly: %v", got)
			}
			for _, call := range d.fake.calls {
				if strings.HasPrefix(call, "service:") && tc.stackHost != "" {
					t.Errorf("the reviewed path ran for a stack on another host: %s", call)
				}
			}
		})
	}
}

// A pull with registry credentials reaches the host's engine for that one pull,
// bound to the reference's registry. Nothing stores or echoes them.
func TestPairedPullCarriesRegistryCredentialsOnceAndNeverEchoesThem(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	const secret = "synthetic-registry-token"
	withCreds := `{"ref":"registry.example.com/team/app:1","registry":"registry.example.com","registry_user":"synthetic-user","registry_password":"` + secret + `"}`
	w := rig.do("POST", "/api/images/pull?host="+id, withCreds, true)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "event: done") {
		t.Fatalf("pull: %d %s", w.Code, w.Body)
	}
	got := eng.CredentialPulls()
	if len(got) != 1 || got[0].Registry != "registry.example.com" || got[0].Username != "synthetic-user" || got[0].Password != secret {
		t.Fatalf("credentials reaching the engine: %+v", got)
	}
	if strings.Contains(w.Body.String(), secret) {
		t.Error("the pull's progress echoed the password")
	}
	// The next pull has no credentials of its own: the earlier ones were not kept.
	if w := rig.do("POST", "/api/images/pull?host="+id, `{"ref":"registry.example.com/team/app:2"}`, true); w.Code != http.StatusOK {
		t.Fatalf("plain pull: %d %s", w.Code, w.Body)
	}
	if n := len(eng.CredentialPulls()); n != 1 {
		t.Errorf("credentials were reused: %d credentialed pulls", n)
	}
}

// Each of these is refused before anything is pulled, and the password never
// appears in the answer.
func TestPairedPullCredentialRefusals(t *testing.T) {
	t.Parallel()
	const secret = "synthetic-registry-token"
	for _, tc := range []struct {
		name, body string
		local      bool
	}{
		{"partial credentials", `{"ref":"registry.example.com/team/app:1","registry":"registry.example.com","registry_user":"synthetic-user"}`, false},
		{"registry not in the reference", `{"ref":"nginx:1","registry":"registry.example.com","registry_user":"u","registry_password":"` + secret + `"}`, false},
		{"Docker Hub", `{"ref":"docker.io/library/nginx:1","registry":"docker.io","registry_user":"u","registry_password":"` + secret + `"}`, false},
		{"this machine", `{"ref":"registry.example.com/team/app:1","registry":"registry.example.com","registry_user":"u","registry_password":"` + secret + `"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newHostsAPIRig(t, true)
			eng := hosttest.NewEngine("e1", apiRunning("web"))
			id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
			path := "/api/images/pull?host=" + id
			if tc.local {
				path = "/api/images/pull"
			}
			w := rig.do("POST", path, tc.body, true)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("the refusal echoed the password: %s", w.Body)
			}
			if n := len(eng.CredentialPulls()) + len(eng.Pulls()) + len(rig.local.Pulls()); n != 0 {
				t.Errorf("something was pulled: %d", n)
			}
		})
	}
}

// Read-only access is refused before credentials are sent, as any pull is.
func TestPairedPullWithCredentialsRefusedOnReadOnlyAccess(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	id, _ := rig.pair("viewer", agentapi.Access_ACCESS_READ_ONLY, eng)
	body := `{"ref":"registry.example.com/team/app:1","registry":"registry.example.com","registry_user":"u","registry_password":"synthetic-registry-token"}`
	if w := rig.do("POST", "/api/images/pull?host="+id, body, true); w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if n := len(eng.CredentialPulls()); n != 0 {
		t.Errorf("credentials were sent to a read-only host: %d", n)
	}
}

// A browser session's pull with credentials needs the CSRF header; without it
// nothing is pulled.
func TestPairedPullWithCredentialsNeedsCSRFForASession(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	cookie, csrf := rig.session(t)
	body := `{"ref":"registry.example.com/team/app:1","registry":"registry.example.com","registry_user":"u","registry_password":"synthetic-registry-token"}`
	send := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/images/pull?host="+id, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", cookie)
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		w := httptest.NewRecorder()
		rig.router.ServeHTTP(w, req)
		return w
	}
	if w := send(""); w.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d %s", w.Code, w.Body)
	}
	if n := len(eng.CredentialPulls()); n != 0 {
		t.Fatalf("pulled without CSRF: %d", n)
	}
	if w := send(csrf); w.Code != http.StatusOK {
		t.Fatalf("with CSRF: %d %s", w.Code, w.Body)
	}
}
