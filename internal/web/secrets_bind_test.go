package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/testutil"
)

type folderProviders struct{ oneValue }

func (folderProviders) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "inf", Kind: "Infisical", Folder: "/approved"}}
}

// A granted secret is bound from its own row, and a stack that still lacks one
// says so after it is made and when a plan is refused for it.
func TestGrantedSecretsAreBoundWhereTheyAreNamed(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	recipes := testutil.Recipes(t, "")
	r.handler.Recipes = recipes
	m := secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), r.store))
	m.SetProviders(folderProviders{})
	r.handler.Secrets = m
	r.host.Grants = []*agentapi.SecretGrant{{Name: "db-password", Mode: 0o400}}
	r.host.Secrets = fileStates(map[string]string{"db-password": "missing"})

	panel := r.do("GET", "/web/stacks/synthetic/web/managed-secrets", r.session, nil).Body.String()
	for _, want := range []string{
		`aria-label="Bind db-password to a provider"`,
		`<input type="hidden" name="name" value="db-password">`,
		`name="folder" value="/approved"`,
		"Bind another name",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q:\n%s", want, panel)
		}
	}

	w := r.post("/web/stacks", url.Values{"name": {"fresh"}, "filename": {"compose.pkl"}, "filecontent": {`amends "dill.pkl"`}})
	location := w.Header().Get("HX-Redirect")
	if location != "/stacks/synthetic/fresh?secret=db-password" {
		t.Fatalf("after creating: %q %s", location, w.Body.String())
	}
	// The new stack opens on its Overview, and so does nothing but say what is
	// lacking; a later visit says it too.
	if body := r.page(location); !strings.Contains(body, `data-default-tab="Overview"`) {
		t.Error("the new stack does not open on its Overview")
	}
	for _, at := range []string{location, "/stacks/synthetic/fresh"} {
		if body := r.page(at); !strings.Contains(body, `hx-get="/web/stacks/synthetic/fresh/needed-secrets"`) {
			t.Errorf("%s does not read the line", at)
		}
	}
	if body := r.page("/web/stacks/synthetic/fresh/needed-secrets"); !strings.Contains(body, "1 secret missing") || !strings.Contains(body, `<span class="ui-mono">db-password</span>`) || !strings.Contains(body, `href="/stacks/synthetic/fresh?tab=variables">Set</a>`) {
		t.Errorf("the line does not say the secret is lacking: %s", body)
	}

	r.host.Refusal = &agentapi.Refusal{Reason: "secret_file_unavailable"}
	if refused := r.plan(nil); !strings.Contains(refused, `href="/stacks/synthetic/web?tab=variables" data-host-secrets-link`) {
		t.Errorf("refusal has no way to the panel: %s", refused)
	}
}
