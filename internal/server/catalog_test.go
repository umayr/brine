package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
)

// catalogServer is Brine with its own agent taking secret files, and variables.
func catalogServer(t *testing.T) typedFixture {
	t.Helper()
	f := typedServer(t)
	variables, err := configvars.New(f.s.cfg.DataDir, f.st)
	if err != nil {
		t.Fatal(err)
	}
	f.runner.Variables = variables
	// The fixture's host takes a write only with this owner and mode.
	f.host.grants = []*agentapi.SecretGrant{{Name: "admin-password", Uid: 7, Gid: 8, Mode: 0o440}, {Name: "db-password", Uid: 7, Gid: 8, Mode: 0o440}}
	f.log(t)
	return f
}

func (f typedFixture) api(body string, headers map[string]string) (int, string) {
	w := request(f.s, http.MethodPost, "/api/catalog/stacks", body, headers)
	return w.Code, w.Body.String()
}

func TestCatalogAPIListsAndMakes(t *testing.T) {
	f := catalogServer(t)
	w := request(f.s, http.MethodGet, "/api/catalog", "", bearer)
	var list struct {
		Apps []struct{ Source, ID, From string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK || len(list.Apps) != 12 || list.Apps[0].Source != "brine" || list.Apps[0].From != "Brine" {
		t.Fatal(w.Code, err, w.Body)
	}

	code, body := f.api(`{"source":"brine","app":"uptime-kuma","name":"kuma","values":{"port":"3999"}}`, bearer)
	if code != http.StatusCreated || !strings.Contains(body, `"secrets_needed":[]`) {
		t.Fatal(code, body)
	}
	recipe, err := f.st.ReadFile("kuma", "compose.pkl")
	if err != nil || !strings.Contains(recipe, `name = "kuma"`) {
		t.Fatal(recipe, err)
	}
	if values, err := f.runner.Variables.Values("kuma"); err != nil || values["PORT"] != "3999" || values["ENGINE"] != "docker" || len(values) != 2 {
		t.Fatal(values, err)
	}
	if calls := f.log(t); calls != "" {
		t.Fatal("the host was asked to do something:", calls)
	}
	if !strings.Contains(auditFile(t, f.s), `"stack.create"`) {
		t.Fatal("not audited")
	}

	// A token types no secret: the stack is made and the answer names them.
	code, body = f.api(`{"source":"brine","app":"miniflux","name":"reader"}`, bearer)
	if code != http.StatusCreated || !strings.Contains(body, `"secrets_needed":["admin-password","db-password"]`) || len(f.sent()) != 0 {
		t.Fatal(code, body, f.sent())
	}

	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"existing stack": {`{"source":"brine","app":"uptime-kuma","name":"kuma"}`, http.StatusBadRequest},
		"a secret":       {`{"source":"brine","app":"miniflux","name":"other","values":{"db-password":"` + typedMarker + `"}}`, http.StatusBadRequest},
		"unknown value":  {`{"source":"brine","app":"uptime-kuma","name":"other","values":{"x":"1"}}`, http.StatusBadRequest},
		"bad value":      {`{"source":"brine","app":"uptime-kuma","name":"other","values":{"port":"0"}}`, http.StatusBadRequest},
		"secret name":    {`{"source":"brine","app":"miniflux","name":"other_1"}`, http.StatusBadRequest},
		"unpaired host":  {`{"source":"brine","app":"uptime-kuma","name":"other","host":"nope"}`, http.StatusBadRequest},
		"unknown app":    {`{"source":"brine","app":"nope","name":"other"}`, http.StatusNotFound},
		"unknown source": {`{"source":"nope","app":"uptime-kuma","name":"other"}`, http.StatusNotFound},
		"unknown key":    {`{"source":"brine","app":"uptime-kuma","name":"other","deploy":true}`, http.StatusBadRequest},
	} {
		if code, body := f.api(tc.body, bearer); code != tc.code || strings.Contains(body, typedMarker) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if _, err := f.st.Get("other"); err == nil {
		t.Fatal("a refused request made a stack")
	}
	if strings.Contains(auditFile(t, f.s), typedMarker) {
		t.Fatal("a secret is in the audit log")
	}
}

// A host whose agent takes no secret files offers no app that needs one.
func TestCatalogNeedsAHostThatTakesSecrets(t *testing.T) {
	s, st, runner, _ := dispatcherServer(t)
	variables, err := configvars.New(s.cfg.DataDir, st)
	if err != nil {
		t.Fatal(err)
	}
	runner.Variables = variables
	w := request(s, http.MethodPost, "/api/catalog/stacks", `{"source":"brine","app":"miniflux","name":"reader"}`, bearer)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cannot take secret files") {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := st.Get("reader"); err == nil {
		t.Fatal("a stack was made")
	}
}

func TestCatalogDenials(t *testing.T) {
	f := withStack(t)
	const body = `{"source":"brine","app":"uptime-kuma","name":"kuma"}`
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		p := f.session(t, "sso:"+role.String(), role)
		for _, r := range []*http.Request{f.as(p, true, http.MethodGet, "/api/catalog"), f.as(p, true, http.MethodPost, "/api/catalog/stacks")} {
			if w := f.send(r); w.Code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", role, r.Method, r.URL.Path, w.Code)
			}
		}
	}
	if w := request(f.s, http.MethodPost, "/api/catalog/stacks", body, nil); w.Code != http.StatusUnauthorized {
		t.Error("signed out:", w.Code)
	}
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	if w := f.send(f.as(owner, false, http.MethodPost, "/api/catalog/stacks")); w.Code != http.StatusForbidden {
		t.Error("no CSRF token:", w.Code)
	}
}
