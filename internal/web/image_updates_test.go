package web

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// deployOnce deploys the rig's stack, so that there is something to check.
func deployOnce(t *testing.T, r *deployRig) *updates.Checker {
	t.Helper()
	checker := r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
	review := r.post("/web/stacks/local/web/host/plan", nil).Body.String()
	if w := r.post("/web/stacks/local/web/host/apply", map[string][]string{"request": {requestID(t, review)}, "take_over": {"on"}}); w.Code != 200 || r.host.Applies != 1 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	return checker
}

func TestImageUpdatesAreShownAndCheckedNow(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, hosttest.Unchanged())
			page := func() string { return r.do("GET", "/stacks/local/web", r.session, nil).Body.String() }
			r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
			if strings.Contains(page(), `id="stack-updates"`) {
				t.Fatal("a stack never deployed has nothing to say")
			}
			deployOnce(t, r)
			r.handler.Metrics = true
			if out := page(); !strings.Contains(out, "Not checked since the last deploy") {
				t.Fatalf("no reason: %s", out)
			}

			out := r.post("/web/stacks/local/web/updates", nil).Body.String()
			for _, want := range []string{"Newer: web", "Not known: db (the registry needs a login", "checked "} {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q: %s", want, out)
				}
			}
			if !strings.Contains(page(), "Newer: web") {
				t.Fatal("the page does not say it")
			}
			if list := r.do("GET", "/web/stacks", r.session, nil).Body.String(); !strings.Contains(list, "data-stack-update") {
				t.Fatalf("list: %s", list)
			}
			var answer struct {
				Known    bool
				Services []map[string]any
			}
			w := r.do("GET", "/api/stacks/local/web/updates", hostsBearer(), nil)
			if json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.Known || len(answer.Services) != 2 || strings.Contains(w.Body.String(), "sha256:run") {
				t.Fatalf("api: %d %s", w.Code, w.Body)
			}
			if w := r.do("POST", "/api/stacks/local/web/updates", hostsBearer(), nil); w.Code != 200 || len(r.host.Checked) != 4 {
				t.Fatalf("api check: %d %s", w.Code, w.Body)
			}
			metrics := string(r.handler.metrics.collectMetrics("v1", time.Now()))
			if !strings.Contains(metrics, `stack="web",service="web",state="available"} 1`) || !strings.Contains(metrics, "brine_stack_update_check_timestamp_seconds{") {
				t.Fatalf("metrics: %s", metrics)
			}
		})
	}
}

// The page has the Dashboard's line: Review plans the update, and a pinned
// image, which an update does not fetch, leads to the recipe.
func TestTheStackPageSaysThatAnUpdateWaits(t *testing.T) {
	t.Parallel()
	for state, want := range map[agentapi.UpdateState][]string{
		agentapi.UpdateState_UPDATE_STATE_AVAILABLE:    {"Image update waiting", `hx-vals='{"action":"update"}' hx-target="#plan-result" hx-swap="innerHTML" hx-sync="this:drop" hx-request='{"timeout":1500000}' hx-disabled-elt="this">Review</button>`},
		agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED: {"Newer image, held by the recipe", `href="/stacks/synthetic/web/edit" aria-label="Edit the recipe">Edit</a>`},
	} {
		r, _ := updateRig(t, "paired", hosttest.Unchanged())
		deployOnce(t, r)
		page := func() string { return r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String() }
		if strings.Contains(page(), `id="stack-update"`) {
			t.Fatal("nothing was found yet")
		}
		r.host.UpdateState = state
		r.post("/web/stacks/synthetic/web/updates", nil)
		out := page()
		for _, s := range want {
			if !strings.Contains(out, r.onHost(s)) {
				t.Errorf("%v: missing %q", state, s)
			}
		}
	}
}

// A stack that is down was not compared with anything.
func TestAStackWithNothingRunningIsNotUpToDate(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.Unchanged())
	deployOnce(t, r)
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING
	out := r.post("/web/stacks/local/web/updates", nil).Body.String()
	if !strings.Contains(out, "Nothing running to check") || strings.Contains(out, "Nothing newer") {
		t.Fatal(out)
	}
}

func TestImageUpdatesRefuseWithoutTheOwner(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.Unchanged())
	checker := deployOnce(t, r)
	cookie := map[string]string{"Cookie": r.session["Cookie"]}
	wrong := map[string]string{"Cookie": r.session["Cookie"], "X-CSRF-Token": "nope"}
	for _, path := range []string{"/web/stacks/local/web/updates", "/api/stacks/local/web/updates", "/settings/updates"} {
		for name, header := range map[string]map[string]string{"nobody": nil, "no csrf": cookie, "wrong csrf": wrong} {
			if w := r.do("POST", path, header, nil); w.Code == 200 || w.Code == 204 {
				t.Fatalf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	if w := r.do("GET", "/api/stacks/local/web/updates", nil, nil); w.Code == 200 {
		t.Fatal(w.Code)
	}
	if w := r.do("POST", "/settings/updates", hostsBearer(), map[string][]string{"days": {"0"}}); w.Code != 403 {
		t.Fatal("the token changes the setting", w.Code)
	}
	if w := r.post("/web/stacks/local/nosuch/updates", nil); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if len(r.host.Checked) != 0 || !checker.Enabled() {
		t.Fatal("a refused request did something", r.host.Checked)
	}
	if w := r.post("/settings/updates", map[string][]string{"days": {"0"}}); !strings.Contains(w.Body.String(), "Saved.") || checker.Enabled() {
		t.Fatal("off", w.Code, w.Body.String())
	}
	body := r.do("GET", "/settings/updates", r.session, nil).Body.String()
	if !strings.Contains(body, `id="image-updates"`) || strings.Contains(body, `aria-describedby="image-updates-help" checked`) {
		t.Fatal(body)
	}
	if w := r.post("/settings/updates", map[string][]string{"enabled": {"on"}, "days": {"0"}}); !strings.Contains(w.Body.String(), "Saved.") || !checker.Enabled() {
		t.Fatal("on", w.Code)
	}
}

func TestAnUpdateIsAnEventOncePerDigest(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.Unchanged())
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	endpoint, _, err := svc.SaveEndpoint(context.Background(), webhooks.Endpoint{Name: "a", URL: "https://example.com/h", Events: []string{"image.update_available"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r.handler.Webhooks, r.handler.Triggers = svc, nil
	deployOnce(t, r)
	r.post("/web/stacks/local/web/updates", nil)
	// Forgetting what was told of must still not repeat the event.
	r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
	r.post("/web/stacks/local/web/updates", nil)
	sent, err := svc.Deliveries(context.Background(), endpoint.ID)
	if err != nil || len(sent) != 1 || sent[0].Event.Stack.Name != "web" {
		t.Fatalf("%v %+v", err, sent)
	}
}
