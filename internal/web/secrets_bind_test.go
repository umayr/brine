package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/store"
)

type folderProviders struct{ oneValue }

func (folderProviders) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "inf", Kind: "Infisical", Folder: "/approved"}}
}

// A granted secret is bound from its own row, and a stack that still lacks one
// says so after it is made and when a plan is refused for it.
func TestGrantedSecretsAreBoundWhereTheyAreNamed(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	m := secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), r.store))
	m.Providers = folderProviders{}
	r.handler.EnableSecrets(m)
	r.host.grants = []*agentapi.SecretGrant{{Name: "db-password", Mode: 0o400}}
	r.host.secrets = &agentapi.SecretStatusResponse{}

	panel := r.do("GET", "/web/stacks/web/managed-secrets", r.session, nil).Body.String()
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

	w := r.post("/web/stacks", url.Values{"name": {"fresh"}, "pkl_content": {`amends "dill.pkl"`}})
	location := w.Header().Get("HX-Redirect")
	if location != "/stacks/fresh/edit?secret=db-password" {
		t.Fatalf("after creating: %q %s", location, w.Body.String())
	}
	for _, page := range []string{location, "/stacks/fresh?secret=db-password"} {
		if body := r.do("GET", page, r.session, nil).Body.String(); !strings.Contains(body, `href="/stacks/fresh?tab=variables">Secrets</a>`) {
			t.Errorf("%s does not say the secret is lacking", page)
		}
	}

	r.host.refusal = &agentapi.Refusal{Reason: "secret_file_unavailable"}
	if refused := r.plan(nil); !strings.Contains(refused, `href="/stacks/web?tab=variables" data-host-secrets-link`) {
		t.Errorf("refusal has no way to the panel: %s", refused)
	}
}
