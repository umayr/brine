package web

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
)

// fileStates is a host's answer about secret files: a status for each name.
func fileStates(status map[string]string) *agentapi.SecretStatusResponse {
	states := &agentapi.SecretStates{}
	for name, s := range status {
		states.Items = append(states.Items, &agentapi.SecretState{Grant: &agentapi.SecretGrant{Name: name, Mode: 0o400}, Status: s})
	}
	return &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: states}}
}

// presentWriter is a host that takes a typed value.
type presentWriter struct{ secretfiles.Writer }

func (presentWriter) Status(context.Context, string, secretfiles.Requirement) (string, bool, error) {
	return "missing", false, nil
}
func (presentWriter) Write(context.Context, string, secretfiles.Requirement, []byte) error {
	return nil
}

// The stack's page says which secrets have no value, by the rule a Plan is
// refused by, and says nothing when that cannot be known.
func TestStackPageSaysWhichSecretsAreNeeded(t *testing.T) {
	t.Parallel()
	r, dir := newLocalDeployRig(t)
	m := secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), r.store))
	m.SetProviders(folderProviders{})
	r.handler.Secrets = m
	r.host.Grants = []*agentapi.SecretGrant{{Name: "api-token", Mode: 0o400}, {Name: "db-password", Mode: 0o400}}

	const at = "/web/stacks/synthetic/web/needed-secrets"
	line := func(header map[string]string) string {
		t.Helper()
		w := r.do("GET", at, header, nil)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
		}
		return w.Body.String()
	}
	says := func(when, body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s: lacks %q: %s", when, want, body)
			}
		}
	}
	const set = `href="/stacks/synthetic/web?tab=variables">Set</a>`

	// The page itself asks no host and only holds the line's place.
	page := r.page("/stacks/synthetic/web")
	says("page", page, `id="stack-secrets-needed"`, `hx-get="`+at+`"`)
	if strings.Contains(page, "secrets missing") || strings.Contains(page, "db-password") {
		t.Errorf("the page does not wait for the line: %s", page)
	}

	r.host.Secrets = fileStates(map[string]string{"api-token": "missing", "db-password": "owner_mismatch"})
	says("missing", line(r.session), "2 secrets missing", `<span class="ui-mono">api-token</span>`, `<span class="ui-mono">db-password</span>`, set)

	// An API token reads the panel and sets nothing.
	token := line(hostsBearer())
	says("token", token, "2 secrets missing")
	if strings.Contains(token, set) {
		t.Errorf("a token is offered Set: %s", token)
	}

	r.host.Secrets = fileStates(map[string]string{"api-token": "present", "db-password": "missing"})
	says("one left", line(r.session), "1 secret missing", "db-password")
	r.host.Secrets = fileStates(map[string]string{"api-token": "present", "db-password": "present"})
	if body := line(r.session); body != "" {
		t.Errorf("all set: %s", body)
	}

	// A host that does not say claims nothing, about the files or the grants.
	for when, answer := range map[string]*agentapi.SecretStatusResponse{
		"no states":   {},
		"unavailable": fileStates(map[string]string{"api-token": "unavailable", "db-password": "unavailable"}),
	} {
		r.host.Secrets = answer
		if body := line(r.session); body != "" {
			t.Errorf("%s: %s", when, body)
		}
	}
	r.host.Secrets = fileStates(map[string]string{"api-token": "missing", "db-password": "missing"})
	dir.down = true
	if body := line(r.session); body != "" {
		t.Errorf("silent host: %s", body)
	}
	dir.down = false

	// Brine writes a bound value before a Plan.
	if err := m.Store.Set("web", "api-token", 0, "admin", &secretfiles.Binding{Connection: "inf", Kind: secrets.KindInfisical, Folder: "/approved", Key: "API_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	body := line(r.session)
	says("bound", body, "1 secret missing", "db-password")
	if strings.Contains(body, "api-token") {
		t.Errorf("a bound secret is named: %s", body)
	}

	// A Plan refuses a value typed for another host, though a file is there.
	required := []secretfiles.Requirement{{Name: "db-password", Mode: "0400"}}
	if err := m.Type(context.Background(), "web", "web", "elsewhere", "db-password", 1, "admin", required, presentWriter{}, []byte("synthetic"), nil); err != nil {
		t.Fatal(err)
	}
	r.host.Secrets = fileStates(map[string]string{"api-token": "present", "db-password": "present"})
	says("typed elsewhere", line(r.session), "1 secret missing", "db-password")

	if w := r.do("GET", at, nil, nil); w.Code == 200 || strings.Contains(w.Body.String(), "db-password") {
		t.Errorf("without sign-in: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("GET", "/web/stacks/synthetic/none/needed-secrets", r.session, nil); w.Code != 404 {
		t.Errorf("unknown stack: %d", w.Code)
	}
}
