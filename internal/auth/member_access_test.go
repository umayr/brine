package auth

import (
	"net/http/httptest"
	"testing"
)

func TestMemberPermissions(t *testing.T) {
	for _, tc := range []struct {
		method, path            string
		viewer, operator, admin bool
	}{
		{"GET", "/api/stacks/media/containers", true, true, true}, {"GET", "/api/stacks/other/containers", false, false, true}, {"GET", "/api/stacks", false, false, true}, {"POST", "/api/stacks/media/restart", false, true, true}, {"POST", "/api/stacks/other/start", false, false, true}, {"GET", "/api/stacks/media/start", false, false, false}, {"POST", "/api/stacks/media/teardown", false, false, false}, {"GET", "/api/stacks/media/containers?stack=other", false, false, false}, {"GET", "/settings/general", false, false, false}, {"GET", "/settings/backup", false, false, false}, {"POST", "/settings/backup/run", false, false, false}, {"GET", "/api/stacks/media/files", false, false, false}, {"POST", "/logout", true, true, true}} {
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
