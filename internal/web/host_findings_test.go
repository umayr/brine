package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

func describedAs(kind agentapi.EngineKind) *agentapi.DescribeResponse {
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: kind, Id: "podman:one"}}
}

// A stack that deploys to a Podman host is checked against that host's engine,
// not the engine Brine itself runs on.
func TestHostStackOverviewShowsTheHostsEngine(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.dir.Listed[0].Description = describedAs(agentapi.EngineKind_ENGINE_KIND_PODMAN)
	testutil.Create(t, r.store, "pod", "amends \"x\"\nengine = \"podman\"\n")
	testutil.OK(t, r.store.SetHost("pod", "h1"))
	body := r.do("GET", "/stacks/local/pod", r.session, nil).Body.String()
	if !strings.Contains(body, `<dt>Engine</dt><dd>podman</dd>`) || strings.Contains(body, "Engine mismatch") || strings.Contains(body, "Deploy unavailable") {
		t.Fatalf("podman stack on a podman host: %s", body)
	}

	// The file says docker, the host runs podman: Plan is off, with the host named.
	testutil.Create(t, r.store, "dock", "amends \"x\"\nengine = \"docker\"\n")
	testutil.OK(t, r.store.SetHost("dock", "h1"))
	body = r.do("GET", "/stacks/local/dock", r.session, nil).Body.String()
	if !strings.Contains(body, "This Pkl declares docker, but edge runs podman.") || !strings.Contains(body, "Plan is disabled until the file matches the host's engine.") {
		t.Fatalf("docker stack on a podman host: %s", body)
	}
	if !strings.Contains(body, "change the recipe's engine to the host's first.") {
		t.Fatalf("screen-reader reason: %s", body)
	}
	plan := body[strings.Index(body, `id="host-plan-button"`):]
	if !strings.Contains(plan[:strings.Index(plan, ">")], " disabled") {
		t.Fatalf("plan button is not disabled: %s", plan[:strings.Index(plan, ">")])
	}

	// The page's Plan is refused by the server too, before anything is sent.
	if w := r.post("/web/stacks/local/dock/host/plan", url.Values{}); !strings.Contains(w.Body.String(), "Engine mismatch") || !strings.Contains(w.Body.String(), "Nothing was sent.") {
		t.Fatalf("plan of a mismatch: %s", w.Body.String())
	}

	// Stop and down are not gated, as locally: a wrong recipe can still be taken
	// down. Plan is the one that is refused.
	body = r.do("GET", "/stacks/local/dock", r.session, nil).Body.String()
	for _, id := range []string{"host-stop-button", "host-down-button"} {
		button := body[strings.Index(body, `id="`+id+`"`):]
		if strings.Contains(button[:strings.Index(button, ">")], " disabled") {
			t.Fatalf("%s is disabled on a mismatched stack: %s", id, button[:strings.Index(button, ">")])
		}
	}
	for _, action := range []string{"stop", "down"} {
		w := r.post("/web/stacks/local/dock/host/plan", url.Values{"action": {action}})
		if strings.Contains(w.Body.String(), "Engine mismatch") || len(r.host.PlanReqs) == 0 {
			t.Fatalf("%s of a mismatched stack was refused: %s", action, w.Body.String())
		}
		r.host.PlanReqs = nil
	}

	// A host that has not reported its engine is unknown, never a mismatch.
	r.dir.Listed[0].Description = nil
	body = r.do("GET", "/stacks/local/dock", r.session, nil).Body.String()
	if !strings.Contains(body, `<dt>Engine</dt><dd>unknown`) || strings.Contains(body, "Engine mismatch") {
		t.Fatalf("host engine unknown: %s", body)
	}
}

// Dill names the files behind secret_file_unavailable; the page shows them.
func TestHostRefusalNamesTheSecretFiles(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	r.host.Refusal = &agentapi.Refusal{Reason: "secret_file_unavailable", Secrets: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "api-token", Mode: 0o400}, Status: "owner_mismatch"},
		{Grant: &agentapi.SecretGrant{Name: "db-password", Mode: 0o400}, Status: "missing"},
	}}
	body := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
	if !strings.Contains(body, "Secret files the host cannot use: api-token (owner_mismatch), db-password (missing)") || !strings.Contains(body, ">secret_file_unavailable<") ||
		!strings.Contains(body, "a provider binding or a typed value, or fix each file named on the host as its status says") {
		t.Fatalf("refusal: %s", body)
	}
	// The API says the same words.
	_, err := r.handler.Deploys.Plan(context.Background(), "web", "api: admin", "up")
	if words := r.handler.RefusalWords(context.Background(), "web", err); err == nil ||
		!strings.Contains(words, "Secret files the host cannot use: api-token (owner_mismatch), db-password (missing).") {
		t.Fatalf("API words: %q %v", words, err)
	}
}

// A secret the recipe grants two ways is said in Dill's words, not as a file to
// fix or a source to give it.
func TestHostRefusalSaysWhatConflicts(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	const said = "Secret db is granted with different uid, gid or mode: the service web has uid 0, gid 0, mode 0400; the job backup has uid 999, gid 0, mode 0400. Give every grant of it the same uid, gid and mode in the recipe."
	r.host.Refusal = &agentapi.Refusal{Reason: "secret_file_unavailable", Detail: said, Secrets: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "db"}, Status: "conflicting_grants"},
	}}
	body := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
	if !strings.Contains(body, said+" Nothing was sent") || strings.Contains(body, "(conflicting_grants)") ||
		strings.Contains(body, "a provider binding") || strings.Contains(body, "data-host-secrets-link") {
		t.Fatalf("refusal: %s", body)
	}
	// Beside a file that only has to be fixed, each is named with what is wrong.
	r.host.Refusal.Secrets = append(r.host.Refusal.Secrets, &agentapi.SecretState{Grant: &agentapi.SecretGrant{Name: "api"}, Status: "missing"})
	body = r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
	if !strings.Contains(body, "db (granted with different uid, gid or mode), api (missing)") || !strings.Contains(body, "data-host-secrets-link") {
		t.Fatalf("mixed refusal: %s", body)
	}
}

// Each coded refusal about secrets says what to fix, beside the reason as
// reported.
func TestSecretRefusalsSayWhatToFix(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	for _, tc := range []struct {
		refusal *agentapi.Refusal
		want    []string
	}{
		{&agentapi.Refusal{Reason: "secret_file_external"}, []string{"not written by Dill", "Move or delete that file on the host, then plan again", ">secret_file_external<"}},
	} {
		r.host.Refusal = tc.refusal
		body := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q: %s", tc.refusal.GetReason(), want, body)
			}
		}
	}
}

// "Engine error" alone helps no one: the page and the API say what the engine said.
func TestAnEngineErrorIsSaidInItsOwnWords(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	r.host.Refusal = &agentapi.Refusal{Reason: "engine_error", Detail: "listing volumes: no such volume"}
	const want = "Reason: engine error. Listing volumes: no such volume"
	if body := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String(); !strings.Contains(body, want) {
		t.Errorf("page: %s", body)
	}
	_, err := r.handler.Deploys.Plan(context.Background(), "web", "api: admin", "up")
	if words := r.handler.RefusalWords(context.Background(), "web", err); !strings.Contains(words, want) {
		t.Errorf("API: %q", words)
	}
}

func TestAPIWordsKeepAFileNameAsItIs(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	words := r.handler.RefusalWords(context.Background(), "web", &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed",
		Diagnostics: []*agentapi.Diagnostic{{File: "compose.pkl", Line: 6, Message: "Expected a number."}}}})
	if !strings.Contains(words, "compose.pkl:6: Expected a number.") {
		t.Fatalf("words: %q", words)
	}
}
