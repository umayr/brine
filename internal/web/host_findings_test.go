package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
)

func describedAs(kind agentapi.EngineKind) *agentapi.DescribeResponse {
	return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Kind: kind, Id: "podman:one"}}
}

// A stack that deploys to a Podman host is checked against that host's engine,
// not the engine Brine itself runs on.
func TestHostStackOverviewShowsTheHostsEngine(t *testing.T) {
	r := newDeployRig(t)
	r.dir.listed[0].Description = describedAs(agentapi.EngineKind_ENGINE_KIND_PODMAN)
	if _, err := r.store.Create("pod", "amends \"x\"\nconfig {\n  engine = \"podman\"\n}\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHost("pod", "h1"); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/stacks/pod", r.session, nil).Body.String()
	if !strings.Contains(body, `<span class="ui-meta-l">Engine</span>podman`) || strings.Contains(body, "Engine mismatch") || strings.Contains(body, "Deploy unavailable") {
		t.Fatalf("podman stack on a podman host: %s", body)
	}

	// The file says docker, the host runs podman: Plan is off, with the host named.
	if _, err := r.store.Create("dock", "amends \"x\"\nconfig {\n  engine = \"docker\"\n}\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHost("dock", "h1"); err != nil {
		t.Fatal(err)
	}
	body = r.do("GET", "/stacks/dock", r.session, nil).Body.String()
	if !strings.Contains(body, "This Pkl declares docker, but edge runs podman.") || !strings.Contains(body, "Plan is disabled until the file matches the host's engine.") {
		t.Fatalf("docker stack on a podman host: %s", body)
	}
	if !strings.Contains(body, "update config.engine to match the host's engine first.") {
		t.Fatalf("screen-reader reason: %s", body)
	}
	plan := body[strings.Index(body, `id="host-plan-button"`):]
	if !strings.Contains(plan[:strings.Index(plan, ">")], " disabled") {
		t.Fatalf("plan button is not disabled: %s", plan[:strings.Index(plan, ">")])
	}

	// The page's Plan is refused by the server too, before anything is sent.
	if w := r.post("/web/stacks/dock/host/plan", url.Values{}); !strings.Contains(w.Body.String(), "Engine mismatch") || !strings.Contains(w.Body.String(), "Nothing was sent.") {
		t.Fatalf("plan of a mismatch: %s", w.Body.String())
	}

	// Stop and down are not gated, as locally: a wrong recipe can still be taken
	// down. Plan is the one that is refused.
	r.host.actions = []string{"up", "stop", "down"}
	body = r.do("GET", "/stacks/dock", r.session, nil).Body.String()
	for _, id := range []string{"host-stop-button", "host-down-button"} {
		button := body[strings.Index(body, `id="`+id+`"`):]
		if strings.Contains(button[:strings.Index(button, ">")], " disabled") {
			t.Fatalf("%s is disabled on a mismatched stack: %s", id, button[:strings.Index(button, ">")])
		}
	}
	for _, action := range []string{"stop", "down"} {
		w := r.post("/web/stacks/dock/host/plan", url.Values{"action": {action}})
		if strings.Contains(w.Body.String(), "Engine mismatch") || len(r.host.planReqs) == 0 {
			t.Fatalf("%s of a mismatched stack was refused: %s", action, w.Body.String())
		}
		r.host.planReqs = nil
	}

	// A host that has not reported its engine is unknown, never a mismatch.
	r.dir.listed[0].Description = nil
	body = r.do("GET", "/stacks/dock", r.session, nil).Body.String()
	if !strings.Contains(body, `<span class="ui-meta-l">Engine</span>unknown`) || strings.Contains(body, "Engine mismatch") {
		t.Fatalf("host engine unknown: %s", body)
	}
}

// Dill names the files behind secret_file_unavailable; the page shows them.
func TestHostRefusalNamesTheSecretFiles(t *testing.T) {
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	r.host.refusal = &agentapi.Refusal{Reason: "secret_file_unavailable", Secrets: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "api-token", Mode: 0o400}, Status: "owner_mismatch"},
		{Grant: &agentapi.SecretGrant{Name: "db-password", Mode: 0o400}, Status: "missing"},
	}}
	body := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
	if !strings.Contains(body, "Reason reported: secret_file_unavailable. Secret files the host cannot use: api-token (owner_mismatch), db-password (missing)") ||
		!strings.Contains(body, "provider connection Brine can reach, or fix each file named on the host as its status says") {
		t.Fatalf("refusal: %s", body)
	}
	// The API says the same words.
	_, err := r.handler.AutomateHostDeploy(context.Background(), "web", "api: admin", "up", "", false, nil)
	if words := r.handler.RefusalWords("web", err); err == nil ||
		!strings.Contains(words, "Secret files the host cannot use: api-token (owner_mismatch), db-password (missing).") {
		t.Fatalf("API words: %q %v", words, err)
	}
}

// Each coded refusal about secrets says what to fix, beside the reason as
// reported.
func TestSecretRefusalsSayWhatToFix(t *testing.T) {
	r := newDeployRig(t)
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		refusal *agentapi.Refusal
		want    []string
	}{
		{&agentapi.Refusal{Reason: "secret_file_external"}, []string{"not written by Dill", "Move or delete that file on the host, then plan again", "Reason reported: secret_file_external"}},
	} {
		r.host.refusal = tc.refusal
		body := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q: %s", tc.refusal.GetReason(), want, body)
			}
		}
	}
}

// The Secrets panel of a host stack shows what the host reports, and unknown
// when the host cannot be asked.
func TestHostSecretStatusComesFromTheHost(t *testing.T) {
	r := newDeployRig(t)
	r.host.secrets = &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: &agentapi.SecretStates{Items: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "api-token"}, Status: "present", Managed: true},
	}}}}
	declared := []secretfiles.Status{{Requirement: secretfiles.Requirement{Name: "api-token", Mode: "0400"}, Status: "missing"}, {Requirement: secretfiles.Requirement{Name: "other", Mode: "0400"}}}
	r.handler.hostSecretStatus(context.Background(), "h1", "web", declared)
	if declared[0].Status != "present" || declared[1].Status != "" {
		t.Fatalf("statuses: %+v", declared)
	}

	// A refusal (for example a read-only host) leaves every status unknown.
	r.host.secrets = &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "permission_denied"}}}
	declared = []secretfiles.Status{{Requirement: secretfiles.Requirement{Name: "api-token", Mode: "0400"}}}
	r.handler.hostSecretStatus(context.Background(), "h1", "web", declared)
	if declared[0].Status != "" {
		t.Fatalf("status after a refusal: %+v", declared)
	}
	if _, err := r.svc.SecretStatus(context.Background(), "nowhere", "web", nil); !errors.Is(err, hosts.ErrNotFound) {
		t.Fatalf("unknown host: %v", err)
	}
}

func TestAPIWordsKeepAFileNameAsItIs(t *testing.T) {
	r := newDeployRig(t)
	words := r.handler.RefusalWords("web", &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed",
		Diagnostics: []*agentapi.Diagnostic{{File: "compose.pkl", Line: 6, Message: "Expected a number."}}}})
	if !strings.Contains(words, "compose.pkl:6: Expected a number.") {
		t.Fatalf("words: %q", words)
	}
}
