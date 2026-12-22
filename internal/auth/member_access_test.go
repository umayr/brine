package auth

import (
	"net/http/httptest"
	"path"
	"strings"
	"testing"
)

func TestMemberPermissions(t *testing.T) {
	for _, tc := range []struct {
		method, path            string
		viewer, operator, admin bool
	}{
		{"GET", "/api/stacks/media/containers", true, true, true}, {"GET", "/api/stacks/other/containers", false, false, true}, {"GET", "/api/stacks", false, false, true}, {"POST", "/api/stacks/media/restart", false, true, true}, {"POST", "/api/stacks/media/stop", false, true, true}, {"POST", "/api/stacks/other/stop", false, false, true}, {"POST", "/api/stacks/media/down", false, false, false}, {"POST", "/api/stacks/media/job", false, false, false}, {"POST", "/api/stacks/media/update", false, false, false}, {"POST", "/api/stacks/media/update/pull", false, false, false}, {"POST", "/api/stacks/media/recover", false, false, false}, {"POST", "/web/stacks/media/host/update-pull", false, false, false}, {"POST", "/web/stacks/media/host/plan", false, false, false}, {"POST", "/web/stacks/media/host/apply", false, false, false}, {"POST", "/api/stacks/media/up", false, false, false}, {"POST", "/api/stacks/other/start", false, false, true}, {"GET", "/api/stacks/media/start", false, false, false}, {"POST", "/api/stacks/media/teardown", false, false, false}, {"POST", "/api/stacks/media/restore-data", false, false, false}, {"POST", "/api/stacks/media/accept-data", false, false, false}, {"GET", "/api/stacks/media/snapshots", false, false, false}, {"GET", "/api/stacks/media/containers?stack=other", false, false, false}, {"GET", "/settings/general", false, false, false}, {"GET", "/settings/backup", false, false, false}, {"POST", "/settings/backup/run", false, false, false}, {"GET", "/api/stacks/media/files", false, false, false}, {"POST", "/logout", true, true, true}, {"GET", "/recipes", false, false, false}, {"GET", "/recipe-stacks/postgres", false, false, false}, {"POST", "/web/recipe-stacks/postgres", false, false, false}} {
		for role, want := range map[string]bool{"viewer": tc.viewer, "operator": tc.operator, "admin": tc.admin} {
			m := memberRecord{Role: role}
			if role != "admin" {
				m.Stacks = []string{"media"}
			}
			if got := m.permits(httptest.NewRequest(tc.method, tc.path, nil)); got != want {
				t.Errorf("%s: %s %s = %t; want %t", role, tc.method, tc.path, got, want)
			}
		}
	}
}

// Probe: the allowlist reads the raw path while the router serves a cleaned one.
// A member must never be admitted by a spelling that differs from the canonical path.
func TestMemberAllowlistRefusesNonCanonicalSpellings(t *testing.T) {
	canonical := []struct{ method, path string }{
		{"GET", "/api/stacks/media/containers"}, {"POST", "/api/stacks/media/restart"}, {"POST", "/logout"}, {"GET", "/api/stacks"},
	}
	for _, c := range canonical {
		i := strings.LastIndex(c.path, "/")
		dir, base := c.path[:i], c.path[i+1:]
		for _, p := range []string{"/" + c.path, dir + "//" + base, dir + "/./" + base, c.path + "/", "/static/.." + c.path, dir + "/x/../" + base, "/api/stacks/media/../media/" + base} {
			for _, role := range []string{"viewer", "operator", "admin"} {
				m := memberRecord{Role: role, Stacks: []string{"media"}}
				req := httptest.NewRequest(c.method, "http://example.test/", nil)
				req.URL.Path = p
				if m.permits(req) && path.Clean(p) != p {
					t.Errorf("%s admitted %s %q, whose cleaned form is %q", role, c.method, p, path.Clean(p))
				}
			}
		}
	}
}
